package backtest

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/ingest"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// The sample files score against the sample customers, which the demo seeds (see
// SampleSnapshots). Regenerate all of them together: `uv run python -m synthetic.sample`.
//
//go:embed sample/*.csv sample/customers.json
var samples embed.FS

var sampleNames = []string{"payouts.csv", "declines.csv", "tracker.csv"}

func Sample(name string) ([]byte, bool) {
	for _, n := range sampleNames {
		if n == name {
			body, err := samples.ReadFile("sample/" + name)
			return body, err == nil
		}
	}
	return nil, false
}

func SampleNames() string { return strings.Join(sampleNames, ", ") }

// SampleSnapshots is the sample customers as ingest snapshots, keyed by customer ID.
func SampleSnapshots() ([]byte, error) { return samples.ReadFile("sample/customers.json") }

// SeedSample ingests the sample customers that aren't on file yet, so the sample files score
// in a demo. Each customer's snapshots are applied in order, through the same ingest path an
// operator uses, so their status history is what the operator's would be.
func SeedSample(ctx context.Context, pool *pgxpool.Pool, actorID string) (int, error) {
	raw, err := SampleSnapshots()
	if err != nil {
		return 0, err
	}
	var customers map[string][]ingest.Snapshot
	if err := json.Unmarshal(raw, &customers); err != nil {
		return 0, fmt.Errorf("read sample customers: %w", err)
	}
	ids := make([]string, 0, len(customers))
	for id := range customers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	seeded := 0
	for _, id := range ids {
		err := store.InTx(ctx, pool, func(q *db.Queries) error {
			existing, err := store.Optional(q.GetCustomer(ctx, id))
			if err != nil || existing != nil {
				return err
			}
			for _, snapshot := range customers[id] {
				actor := lifecycle.Actor{ID: actorID, TraceID: uuid.New()}
				if _, err := ingest.Apply(ctx, q, actor, id, snapshot); err != nil {
					return fmt.Errorf("seed sample customer %s: %w", id, err)
				}
			}
			seeded++
			return nil
		})
		if err != nil {
			return seeded, err
		}
	}
	return seeded, nil
}
