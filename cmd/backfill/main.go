// Command backfill loads an operator's existing customers before a pilot starts, through the same
// ingest API their systems use afterwards:
//
//	PAYOUT_REVIEW_API_KEY=prk_... backfill -api https://payout-review.example -file customers.ndjson
//
// Each line of the file is one customer: {"customer_id": "...", "snapshot": {...}}, the snapshot
// exactly as PUT /ingest/customers/{id} takes it. Resending is safe (rows are matched by the
// operator's own IDs), so a run that stops part-way is simply run again. Lines for one customer
// always go through one worker, in file order. A refused line (a 4xx) is written to the report
// with the API's reasons and the run carries on; busy or failing responses are retried.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxLine     = 2 << 20 // The API takes 1 MB per snapshot; a longer line is reported, not sent.
	maxAttempts = 5
)

type line struct {
	number     int
	customerID string
	snapshot   json.RawMessage
}

type refusal struct {
	Line       int             `json:"line"`
	CustomerID string          `json:"customer_id,omitempty"`
	Status     int             `json:"status,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"`
}

func main() {
	api := flag.String("api", "", "the service's base URL")
	file := flag.String("file", "", "the export: one JSON object per line")
	workers := flag.Int("workers", 4, "requests in flight at once")
	reportPath := flag.String("report", "backfill-refused.ndjson", "where refused lines are written")
	check := flag.Bool("check", false, "read and check the file only; send nothing")
	flag.Parse()
	key := os.Getenv("PAYOUT_REVIEW_API_KEY")
	if *file == "" || (!*check && (*api == "" || key == "")) || *workers < 1 || *workers > 32 {
		fmt.Fprintln(os.Stderr, "usage: PAYOUT_REVIEW_API_KEY=prk_... backfill -api <URL> -file <customers.ndjson> [-workers 4] [-check]")
		os.Exit(2)
	}
	if !*check {
		if err := safeURL(*api); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	in, err := os.Open(*file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer in.Close()
	report, err := os.Create(*reportPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer report.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	b := &backfill{api: strings.TrimRight(*api, "/"), key: key, client: &http.Client{Timeout: 30 * time.Second}, report: json.NewEncoder(report)}
	queues := make([]chan line, *workers)
	var wg sync.WaitGroup
	for i := range queues {
		queues[i] = make(chan line, 64)
		wg.Add(1)
		go func(queue <-chan line) {
			defer wg.Done()
			for l := range queue {
				if !*check {
					b.send(ctx, l)
				}
			}
		}(queues[i])
	}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	number := 0
	for scanner.Scan() && ctx.Err() == nil {
		number++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var parsed struct {
			CustomerID string          `json:"customer_id"`
			Snapshot   json.RawMessage `json:"snapshot"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil || parsed.CustomerID == "" || len(parsed.Snapshot) == 0 || parsed.Snapshot[0] != '{' {
			b.refuse(refusal{Line: number, Reason: "not a line of the form {\"customer_id\": \"...\", \"snapshot\": {...}}"})
			continue
		}
		b.read.Add(1)
		h := fnv.New32a()
		_, _ = h.Write([]byte(parsed.CustomerID))
		// Copy: the scanner reuses its buffer for the next line.
		queues[h.Sum32()%uint32(len(queues))] <- line{number, parsed.CustomerID, append(json.RawMessage(nil), parsed.Snapshot...)}
		if number%1000 == 0 {
			fmt.Printf("read %d lines, sent %d, refused %d\n", number, b.sent.Load(), b.refused.Load())
		}
	}
	scanErr := scanner.Err()
	for _, queue := range queues {
		close(queue)
	}
	wg.Wait()

	if errors.Is(scanErr, bufio.ErrTooLong) {
		fmt.Printf("line %d is over %d bytes: stopped there. Split that customer's history (bulk trades go to POST /ingest/trades).\n", number+1, maxLine)
	} else if scanErr != nil {
		fmt.Println("reading the file:", scanErr)
	}
	verb, sent := "sent", b.sent.Load()
	if *check {
		verb, sent = "would send", b.read.Load() // Nothing was sent: every well-formed line would be.
	}
	fmt.Printf("%d customers read, %s %d, refused %d, failed %d.", b.read.Load(), verb, sent, b.refused.Load(), b.failed.Load())
	if b.refused.Load()+b.failed.Load() > 0 {
		fmt.Printf(" Refused and failed lines are in %s; fix them and run again (resending is safe).", *reportPath)
	}
	fmt.Println()
	if ctx.Err() != nil || scanErr != nil || b.refused.Load()+b.failed.Load() > 0 {
		os.Exit(1)
	}
}

type backfill struct {
	api, key                    string
	client                      *http.Client
	mu                          sync.Mutex
	report                      *json.Encoder
	read, sent, refused, failed atomic.Int64
}

// refuse reports a line the API (or this tool) turned down: fix the line, then resend.
func (b *backfill) refuse(r refusal) {
	b.refused.Add(1)
	b.write(r)
}

// fail reports a line that never got an answer: nothing is wrong with it; resend it later.
func (b *backfill) fail(r refusal) {
	b.failed.Add(1)
	b.write(r)
}

func (b *backfill) write(r refusal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.report.Encode(r)
}

// send PUTs one snapshot, retrying what may succeed later: no answer, 429 and 5xx.
func (b *backfill) send(ctx context.Context, l line) {
	wait := time.Second
	for attempt := 1; ; attempt++ {
		status, body, err := b.put(ctx, l)
		switch {
		case err == nil && status == http.StatusOK:
			b.sent.Add(1)
			return
		case err == nil && status != http.StatusTooManyRequests && status < 500:
			b.refuse(refusal{Line: l.number, CustomerID: l.customerID, Status: status, Response: jsonOrString(body)})
			return
		case attempt == maxAttempts || ctx.Err() != nil:
			reason := fmt.Sprintf("gave up after %d attempts", attempt)
			if err != nil {
				reason += ": " + err.Error()
			}
			b.fail(refusal{Line: l.number, CustomerID: l.customerID, Status: status, Reason: reason, Response: jsonOrString(body)})
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (b *backfill) put(ctx context.Context, l line) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, b.api+"/ingest/customers/"+url.PathEscape(l.customerID), bytes.NewReader(l.snapshot))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+b.key)
	request.Header.Set("Content-Type", "application/json")
	response, err := b.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	return response.StatusCode, body, nil
}

func jsonOrString(body []byte) json.RawMessage {
	if len(body) == 0 {
		return nil
	}
	if json.Valid(body) {
		return body
	}
	quoted, _ := json.Marshal(string(body))
	return quoted
}

// safeURL refuses sending the key in the clear anywhere but this machine.
func safeURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("-api %q: an absolute https URL", raw)
	}
	if host := u.Hostname(); u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return errors.New("-api must be https outside this machine: the key would cross the network in the clear")
	}
	return nil
}
