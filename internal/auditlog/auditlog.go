// Package auditlog streams the audit history to write-once storage, hash-chained, so that even a
// database superuser can't rewrite the past unnoticed: the verifier recomputes the chain from the
// stored segments alone and compares it with the live table.
package auditlog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Sink is write-once storage: a segment, once written, can't be changed or removed through it.
// A FileSink in the demo; in production an object store with a compliance-mode retention lock.
type Sink interface {
	Name() string
	Write(ctx context.Context, segment string, data []byte) error
	Read(ctx context.Context, segment string) ([]byte, error)
	List(ctx context.Context) ([]string, error)
}

// ErrExists is a write to a segment that's already there. Writing the same bytes again is not an
// error (a retried export); different bytes are refused.
var ErrExists = errors.New("segment already written")

// FileSink writes each segment as a new read-only file, refusing to replace one.
type FileSink struct{ Dir string }

func (f FileSink) Name() string { return "file:" + f.Dir }

func (f FileSink) Write(_ context.Context, segment string, data []byte) error {
	if err := os.MkdirAll(f.Dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(f.Dir, segment)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o444)
	if errors.Is(err, fs.ErrExist) {
		existing, readErr := os.ReadFile(path)
		if readErr == nil && bytes.Equal(existing, data) {
			return nil
		}
		return fmt.Errorf("%w: %s", ErrExists, segment)
	}
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func (f FileSink) Read(_ context.Context, segment string) ([]byte, error) {
	return os.ReadFile(filepath.Join(f.Dir, segment))
}

func (f FileSink) List(_ context.Context) ([]string, error) {
	entries, err := os.ReadDir(f.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names) // Zero-padded event IDs sort in chain order.
	return names, nil
}

// Genesis is the hash the chain starts from.
const Genesis = "0000000000000000000000000000000000000000000000000000000000000000"

// Lag keeps an export behind the newest events, so a transaction still open is unlikely to commit
// an event with a lower ID afterwards. The verifier catches one that does.
const Lag = time.Minute

// line is one exported event: its ID, the event exactly as the database rendered it (a string, so
// its bytes are what was hashed), and the chained hash after it.
type line struct {
	ID    int64  `json:"id"`
	Event string `json:"event"`
	Hash  string `json:"hash"`
}

func chain(prev string, canonical string) string {
	sum := sha256.Sum256([]byte(prev + "\n" + canonical))
	return hex.EncodeToString(sum[:])
}

// Exported is what one export did.
type Exported struct {
	Segment string `json:"segment"`
	Events  int    `json:"events"`
}

// Export writes the next segment of events, if any are old enough, then records the checkpoint.
// The segment is written first: a crash between the two leaves a segment the next export writes
// again with the same bytes, which the sink accepts.
func Export(ctx context.Context, pool *pgxpool.Pool, sink Sink, now time.Time) (Exported, error) {
	var last *db.AuditExport
	var events []db.AuditEventsToExportRow
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		if last, err = store.Optional(q.LatestAuditExport(ctx)); err != nil {
			return err
		}
		after := int64(0)
		if last != nil {
			after = last.LastEventID
		}
		events, err = q.AuditEventsToExport(ctx, db.AuditEventsToExportParams{AfterID: after, Before: now.Add(-Lag), MaxEvents: 5000})
		return err
	})
	if err != nil || len(events) == 0 {
		return Exported{}, err
	}
	prev := Genesis
	if last != nil {
		prev = last.Hash
	}
	var buf bytes.Buffer
	hash := prev
	for _, e := range events {
		hash = chain(hash, e.Canonical)
		raw, _ := json.Marshal(line{ID: e.ID, Event: e.Canonical, Hash: hash})
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	first, lastID := events[0].ID, events[len(events)-1].ID
	segment := fmt.Sprintf("%015d-%015d.jsonl", first, lastID)
	if err := sink.Write(ctx, segment, buf.Bytes()); err != nil {
		return Exported{}, err
	}
	err = store.InTx(ctx, pool, func(q *db.Queries) error {
		return q.InsertAuditExport(ctx, db.InsertAuditExportParams{
			Segment: segment, FirstEventID: first, LastEventID: lastID, Events: int32(len(events)),
			PrevHash: prev, Hash: hash, ExportedAt: now,
		})
	})
	return Exported{Segment: segment, Events: len(events)}, err
}

// Report is what the verifier found. Problems empty means the chain, the checkpoints and the live
// table all agree.
type Report struct {
	Segments int      `json:"segments"`
	Events   int      `json:"events"`
	Problems []string `json:"problems"`
}

// Verify recomputes the chain from the stored segments alone, then checks it against the
// checkpoints and the live table: an edited or missing event, a broken chain, a checkpoint that
// disagrees with storage, or an event the database holds that was never exported (committed
// late, or lost and re-created by a restore).
func Verify(ctx context.Context, pool *pgxpool.Pool, sink Sink) (Report, error) {
	report := Report{Problems: []string{}}
	problem := func(format string, args ...any) {
		report.Problems = append(report.Problems, fmt.Sprintf(format, args...))
	}
	segments, err := sink.List(ctx)
	if err != nil {
		return report, err
	}
	stored := map[int64]string{} // Event ID -> the canonical event as exported.
	hashAfter := map[string]string{}
	prev := Genesis
	var maxID int64
	for _, segment := range segments {
		data, err := sink.Read(ctx, segment)
		if err != nil {
			return report, err
		}
		report.Segments++
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 1<<20), 16<<20)
		for scanner.Scan() {
			var l line
			if err := json.Unmarshal(scanner.Bytes(), &l); err != nil {
				problem("segment %s: an unreadable line", segment)
				break
			}
			want := chain(prev, l.Event)
			if l.Hash != want {
				problem("segment %s: the chain breaks at event %d (the stored history was altered)", segment, l.ID)
			}
			prev = l.Hash
			stored[l.ID] = l.Event
			maxID = max(maxID, l.ID)
			report.Events++
		}
		hashAfter[segment] = prev
	}
	var checkpoints []db.AuditExport
	var live []db.AuditEventsCanonicalRow
	err = store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		if checkpoints, err = q.ListAuditExports(ctx); err != nil {
			return err
		}
		live, err = q.AuditEventsCanonical(ctx, db.AuditEventsCanonicalParams{FromID: 0, ToID: maxID})
		return err
	})
	if err != nil {
		return report, err
	}
	for _, c := range checkpoints {
		got, ok := hashAfter[c.Segment]
		switch {
		case !ok:
			problem("checkpoint %s: its segment is missing from %s", c.Segment, sink.Name())
		case got != c.Hash:
			problem("checkpoint %s: records hash %s, storage chains to %s", c.Segment, c.Hash[:12], got[:12])
		}
	}
	if len(checkpoints) != len(segments) {
		problem("%d checkpoints for %d stored segments", len(checkpoints), len(segments))
	}
	seen := map[int64]bool{}
	for _, e := range live {
		seen[e.ID] = true
		exported, ok := stored[e.ID]
		switch {
		case !ok:
			problem("event %d is in the database but was never exported (committed late, or re-created after a restore)", e.ID)
		case exported != e.Canonical:
			problem("event %d differs from its exported copy (edited in the database)", e.ID)
		}
	}
	ids := make([]int64, 0, len(stored))
	for id := range stored {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if !seen[id] {
			problem("event %d was exported but is missing from the database (deleted, or lost in a restore)", id)
		}
	}
	return report, nil
}
