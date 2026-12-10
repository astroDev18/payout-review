package httpapi_test

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"payoutreview/internal/testkit"
)

// The linked-account checks read by (customer, time) and (market, customer) indexes, and run only
// for customers with new trades. This proves it holds at volume: 1 million trades on file, then a
// batch of 1,000 new ones ingested and checked through the API. Run with LOAD_TEST=1.
func TestLoadOneMillionTrades(t *testing.T) {
	if os.Getenv("LOAD_TEST") != "1" {
		t.Skip("set LOAD_TEST=1 to run the 1-million-trade load test")
	}
	env := testkit.New(t)
	start := time.Now()
	// 10,000 customers; every 5 consecutive customers share a device (2,000 linked rings).
	env.Exec(`INSERT INTO customers (id, full_name, kyc_status, account_status, balance_cents, created_at)
		SELECT 'load-' || i, 'Load ' || i, 'verified', 'active', 0, now() - interval '1 year' FROM generate_series(1, 10000) i`)
	env.Exec(`INSERT INTO customer_devices (customer_id, device_id)
		SELECT 'load-' || i, 'ring-' || (i / 5) FROM generate_series(1, 10000) i`)
	env.Exec(`INSERT INTO markets (id, name, market_type, status, updated_at)
		SELECT 'lm-' || i, 'Load market ' || i, 'match_odds', 'open', now() FROM generate_series(1, 1000) i`)
	// 1,000,000 trades over the last 60 days: 100 per customer, spread over the markets.
	env.Exec(`INSERT INTO trades (id, customer_id, market_id, side, stake_cents, price_bp, placed_at, received_at)
		SELECT 'lt-' || i, 'load-' || (1 + i % 10000), 'lm-' || (1 + (i * 7) % 1000),
			CASE WHEN i % 2 = 0 THEN 'buy' ELSE 'sell' END, 1000 + (i % 50) * 100, 20000,
			$1::timestamptz - (i % 86400) * interval '1 minute', $1::timestamptz
		FROM generate_series(1, 1000000) i`, testkit.Now)
	env.Exec(`ANALYZE trades`)
	t.Logf("seeded 1,000,000 trades in %s", time.Since(start).Round(time.Millisecond))

	batch := make([]tr, 1000)
	for i := range batch {
		batch[i] = tr{fmt.Sprintf("new-%d", i), fmt.Sprintf("load-%d", 1+i*10), fmt.Sprintf("lm-%d", 1+i%1000), "buy", 15_00, "2.0",
			testkit.Now.Add(-time.Duration(i) * time.Second), ""}
	}
	start = time.Now()
	r := sendTrades(env, batch...)
	took := time.Since(start)
	if r.Status != http.StatusOK {
		t.Fatalf("batch: %d %s", r.Status, r.Body)
	}
	checked := r.JSON(t)["trade_reviews"].(map[string]any)["customers_checked"]
	t.Logf("1,000 new trades for 1,000 customers, stored and checked (%v customers incl. linked) in %s", checked, took.Round(time.Millisecond))
	if took > 60*time.Second {
		t.Fatalf("a 1,000-trade batch took %s against 1 million trades", took)
	}
}
