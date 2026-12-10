package httpapi_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/testkit"
)

// Daily volume is assumed at 5,000 cases for a mid-size operator until discovery says otherwise;
// the load test runs ten times that.
const (
	loadCustomers          = 500
	withdrawalsPerCustomer = 100 // Per customer: 50,000 in all.
	loadConcurrency        = 32
	loadEvents             = 5000
	queueLatencyBudget     = 500 * time.Millisecond
	queueSamplesPerTarget  = 20
)

// At 10x a mid-size operator's daily volume (50,000 withdrawals through the API, each fully
// investigated), the reviewer's queue pages stay under 500 ms, and 5,000 concurrent signed
// events are each recorded exactly once. Run with LOAD_TEST=1; it takes several minutes.
func TestLoadTenTimesDailyVolume(t *testing.T) {
	if os.Getenv("LOAD_TEST") != "1" {
		t.Skip("set LOAD_TEST=1 to run the 10x daily volume load test")
	}
	env := testkit.New(t)
	start := time.Now()
	parallel(t, loadCustomers, func(i int) error {
		r := env.Call(testkit.Platform, http.MethodPut, fmt.Sprintf("/ingest/customers/load-%03d", i), loadSnapshot(i))
		if r.Status != http.StatusOK {
			return fmt.Errorf("ingest %d: %d %s", i, r.Status, r.Body)
		}
		return nil
	})
	t.Logf("ingested %d customers in %s", loadCustomers, time.Since(start).Round(time.Second))

	start = time.Now()
	total := loadCustomers * withdrawalsPerCustomer
	parallel(t, total, func(n int) error {
		customer, k := n/withdrawalsPerCustomer, n%withdrawalsPerCustomer
		cid := fmt.Sprintf("load-%03d", customer)
		r := env.Call(testkit.Platform, http.MethodPost, "/withdrawals", map[string]any{
			"external_reference": fmt.Sprintf("%s-wd-%03d", cid, k), "customer_id": cid, "payout_method_id": cid + "-card",
			"amount_cents": 1000, "currency": "USD",
		}, "Idempotency-Key", uuid.NewString())
		if r.Status != http.StatusCreated && r.Status != http.StatusOK {
			return fmt.Errorf("submit %d: %d %s", n, r.Status, r.Body)
		}
		return nil
	})
	took := time.Since(start)
	t.Logf("submitted and investigated %d withdrawals in %s (%.0f/s; a day's 10x volume needs 0.6/s)", total, took.Round(time.Second), float64(total)/took.Seconds())
	if n := env.Scalar(`SELECT count(*) FROM cases WHERE case_type = 'withdrawal'`); n != int64(total) {
		t.Fatalf("%v withdrawal cases, want %d", n, total)
	}

	// The queue as the app reads it: its counts, its first page, and a page 10,000 rows deep,
	// reached by cursor (walked once here, then timed).
	deep := ""
	for range 200 {
		r := env.Call(testkit.OpsAdmin, http.MethodGet, "/cases?view=open&limit=50&after="+url.QueryEscape(deep), nil)
		deep = r.Header.Get("X-Next-Cursor")
	}
	for _, target := range []struct{ user, path string }{
		{testkit.Reviewer, "/reviewer/queue"},
		{testkit.Reviewer, "/cases/overview"},
		{testkit.OpsAdmin, "/cases/overview"},
		{testkit.Reviewer, "/cases?view=unclaimed&limit=50"},
		{testkit.OpsAdmin, "/cases?view=open&limit=50"},
		{testkit.OpsAdmin, "/cases?view=open&limit=50&after=" + url.QueryEscape(deep)},
	} {
		var samples []time.Duration
		for range queueSamplesPerTarget {
			began := time.Now()
			if r := env.Call(target.user, http.MethodGet, target.path, nil); r.Status != http.StatusOK {
				t.Fatalf("%s: %d", target.path, r.Status)
			}
			samples = append(samples, time.Since(began))
		}
		slices.Sort(samples)
		p95 := samples[len(samples)*95/100]
		t.Logf("%s over %d open cases: p50 %s, p95 %s", target.path, total, samples[len(samples)/2].Round(time.Millisecond), p95.Round(time.Millisecond))
		if p95 > queueLatencyBudget {
			t.Errorf("%s p95 %s, over the %s budget", target.path, p95, queueLatencyBudget)
		}
	}

	// 5,000 signed alerts at once, each new: every one recorded exactly once, none lost.
	start = time.Now()
	var refused atomic.Int64
	parallel(t, loadEvents, func(n int) error {
		r := env.Alert(map[string]any{"source": "load", "source_id": fmt.Sprintf("load-%05d", n), "kind": "velocity",
			"customer_id": fmt.Sprintf("not-on-file-%05d", n), "title": fmt.Sprintf("Load alert %05d", n),
			"occurred_at": testkit.Now.Add(-time.Minute).Format(time.RFC3339)})
		if r.Status != http.StatusCreated && r.Status != http.StatusOK {
			refused.Add(1)
			return fmt.Errorf("alert %d: %d %s", n, r.Status, r.Body)
		}
		return nil
	})
	t.Logf("sent %d alerts in %s", loadEvents, time.Since(start).Round(time.Second))
	if cases := env.Scalar(`SELECT count(*) FROM alert_cases WHERE source = 'load'`); cases != int64(loadEvents) || refused.Load() != 0 {
		t.Fatalf("%v alert cases from %d events (%d refused): events were lost", cases, loadEvents, refused.Load())
	}
}

// parallel runs fn for 0..n-1 on loadConcurrency workers and fails on the first error.
func parallel(t *testing.T, n int, fn func(int) error) {
	t.Helper()
	jobs := make(chan int)
	var wg sync.WaitGroup
	var first atomic.Value
	for range loadConcurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if err := fn(i); err != nil {
					first.CompareAndSwap(nil, err)
				}
			}
		}()
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if err, _ := first.Load().(error); err != nil {
		t.Fatal(err)
	}
}

// loadSnapshot is a customer with a settled $2,000 deposit and a wallet reserve for each of
// their 100 withdrawals of $10.
func loadSnapshot(i int) map[string]any {
	cid := fmt.Sprintf("load-%03d", i)
	created := testkit.Now.Add(-400 * 24 * time.Hour).Format(time.RFC3339)
	ledger := []map[string]any{{"id": cid + "-dep-l", "kind": "deposit", "amount_cents": 200_000, "deposit_id": cid + "-dep",
		"created_at": testkit.Now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)}}
	for k := range withdrawalsPerCustomer {
		ledger = append(ledger, map[string]any{"id": fmt.Sprintf("%s-res-%03d", cid, k), "kind": "withdrawal_reserve",
			"amount_cents": -1000, "withdrawal_reference": fmt.Sprintf("%s-wd-%03d", cid, k), "created_at": testkit.Now.Add(-time.Hour).Format(time.RFC3339)})
	}
	return map[string]any{
		"full_name": "Load Customer", "kyc_status": "verified", "account_status": "active", "balance_cents": 200_000 - withdrawalsPerCustomer*1000,
		"created_at": created, "login_id": "user-" + cid,
		"payment_methods": []map[string]any{{"id": cid + "-card", "kind": "card", "holder_name": "Load Customer", "holder_type": "individual",
			"fingerprint": "fp-" + cid, "ownership_verified": true, "created_at": created}},
		"device_ids": []string{"dev-" + cid},
		"deposits": []map[string]any{{"id": cid + "-dep", "payment_method_id": cid + "-card", "amount_cents": 200_000, "status": "settled",
			"created_at": testkit.Now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)}},
		"bets": []any{}, "bonuses": []any{}, "risk_alerts": []any{}, "payout_history": []any{},
		"ledger_entries": ledger,
	}
}
