package demo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/auth"
	"payoutreview/internal/domain"
)

// playedTrades is a trading scenario the console plants, sent through the real ingest API as
// the trading platform would send it.
type playedTrades struct {
	Scenario string `json:"scenario"`  // promo_churn, linked_ring, big_stake, void_market
	MarketID string `json:"market_id"` // For void_market.
}

// asPlatform sends one request to the API as the trading platform.
func (o Options) asPlatform(r *http.Request, method, path string, body any) (int, json.RawMessage) {
	raw, _ := json.Marshal(body)
	token, err := auth.IssueToken(o.TokenSecret, "platform-wallet", domain.RolePlatform, time.Minute, time.Now())
	if err != nil {
		return http.StatusInternalServerError, json.RawMessage(`{"error":"token"}`)
	}
	request := httptest.NewRequestWithContext(r.Context(), method, path, bytes.NewReader(raw))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	recorded := httptest.NewRecorder()
	o.API.ServeHTTP(recorded, request)
	return recorded.Code, json.RawMessage(recorded.Body.Bytes())
}

// freshCustomers picks synthetic customers with no open trade review.
func (o Options) freshCustomers(r *http.Request, n int) ([]string, error) {
	rows, err := o.Pool.Query(r.Context(), `SELECT c.id FROM customers c
		WHERE NOT EXISTS (SELECT 1 FROM trade_reviews t JOIN cases k ON k.id = t.id WHERE t.customer_id = c.id AND k.status <> 'decided')
		  AND c.id NOT LIKE 'test-%'
		ORDER BY random() LIMIT $1`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if len(ids) < n {
		return nil, fmt.Errorf("only %d customers without an open trade review; press Load new data", len(ids))
	}
	return ids, rows.Err()
}

func (o Options) playTrades(w http.ResponseWriter, r *http.Request) {
	var played playedTrades
	if err := json.NewDecoder(r.Body).Decode(&played); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	if played.Scenario == "void_market" {
		status, body := o.asPlatform(r, http.MethodPut, "/ingest/markets/"+played.MarketID,
			map[string]any{"name": "Demo market " + played.MarketID, "market_type": "match_odds", "status": "void"})
		writeJSON(w, status, map[string]any{"market_id": played.MarketID, "response": body})
		return
	}
	now := time.Now().UTC()
	tag := uuid.NewString()[:6]
	market := "demo-" + tag
	for id, kind := range map[string]string{market: "match_odds", market + "-cs": "correct_score"} {
		if status, body := o.asPlatform(r, http.MethodPut, "/ingest/markets/"+id, map[string]any{"name": "Demo market " + id, "market_type": kind, "status": "open"}); status != http.StatusOK {
			writeJSON(w, status, map[string]any{"step": "market", "response": body})
			return
		}
	}
	// One promo for every demo: 5x turnover on match odds at 1.5 or more. Resending it is a no-op.
	o.asPlatform(r, http.MethodPut, "/ingest/promos/demo-welcome", map[string]any{"name": "Demo welcome offer", "turnover_multiple": 5,
		"eligible_market_types": []string{"match_odds"}, "min_price": 1.5, "effective_from": "2026-01-01T00:00:00Z"})

	var customers []string
	var trades []map[string]any
	trade := func(customer, m, side string, stake int64, price float64, at time.Time, promo string) {
		t := map[string]any{"id": fmt.Sprintf("demo-%s-%d", tag, len(trades)+1), "customer_id": customer, "market_id": m, "side": side,
			"stake_cents": stake, "price": price, "placed_at": at}
		if promo != "" {
			t["promo_id"] = promo
		}
		trades = append(trades, t)
	}
	var err error
	switch played.Scenario {
	case "promo_churn":
		// A $100 bonus the operator released with $200 of the $500 turnover really met.
		if customers, err = o.freshCustomers(r, 1); err == nil {
			_, err = o.Pool.Exec(r.Context(), `INSERT INTO bonuses (id, customer_id, amount_cents, wagering_required_cents, wagered_cents, status, granted_at, promo_id)
				VALUES ($1, $2, 10000, 50000, 50000, 'completed', $3, 'demo-welcome')`, "demo-bonus-"+tag, customers[0], now.Add(-72*time.Hour))
			c := customers[0]
			trade(c, market, "buy", 200_00, 2.1, now.Add(-48*time.Hour), "demo-welcome")
			trade(c, market+"-cs", "buy", 250_00, 6.5, now.Add(-47*time.Hour), "demo-welcome")
			trade(c, market, "buy", 300_00, 1.12, now.Add(-46*time.Hour), "demo-welcome")
		}
	case "linked_ring":
		// Five accounts on one device, trading opposite sides of one market within minutes.
		if customers, err = o.freshCustomers(r, 5); err == nil {
			for i, c := range customers {
				if _, err = o.Pool.Exec(r.Context(), `INSERT INTO customer_devices (customer_id, device_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, c, "demo-ring-"+tag); err != nil {
					break
				}
				side := "buy"
				if i%2 == 1 {
					side = "sell"
				}
				trade(c, market, side, 250_00, 2.0, now.Add(-time.Duration(30-i*3)*time.Minute), "")
			}
		}
	case "big_stake":
		if customers, err = o.freshCustomers(r, 1); err == nil {
			trade(customers[0], market, "buy", 5_000_00, 1.9, now.Add(-10*time.Minute), "")
		}
	default:
		http.Error(w, "scenario is promo_churn, linked_ring, big_stake or void_market", http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	status, body := o.asPlatform(r, http.MethodPost, "/ingest/trades", map[string]any{"trades": trades})
	writeJSON(w, status, map[string]any{"customers": customers, "market_id": market, "trades": len(trades), "response": body})
}
