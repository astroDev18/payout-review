package testkit

import (
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const day = 24 * time.Hour

// Customer is a seeded customer whose history passes every check, so a test can plant exactly
// one fault and know any hold or reject comes from it.
type Customer struct {
	ID     string
	Name   string
	CardID string
}

// CleanCustomer: verified and active for a year, three settled deposits from one card, three
// $200 payouts, settled bets, and a $900 balance that matches the ledger.
func (e *Env) CleanCustomer(id string) Customer {
	e.T.Helper()
	c := Customer{ID: id, Name: "Ada Lovelace", CardID: id + "-card"}
	e.Exec(`INSERT INTO customers (id, full_name, kyc_status, account_status, balance_cents, created_at)
		VALUES ($1, $2, 'verified', 'active', 0, $3)`, id, c.Name, Now.Add(-365*day))
	e.Exec(
		`INSERT INTO payment_methods (id, customer_id, kind, holder_name, holder_type, fingerprint, ownership_verified, created_at)
		VALUES ($1, $2, 'card', $3, 'individual', $4, true, $5)`,
		c.CardID,
		id,
		c.Name,
		id+"-fingerprint",
		Now.Add(-200*day),
	)
	e.Exec(`INSERT INTO customer_devices (customer_id, device_id) VALUES ($1, $2)`, id, id+"-device")

	for i, daysAgo := range []int{100, 60, 30} {
		depositID := fmt.Sprintf("%s-deposit-%d", id, i+1)
		at := Now.Add(-time.Duration(daysAgo) * day)
		e.Exec(`INSERT INTO deposits (id, customer_id, payment_method_id, amount_cents, status, created_at)
			VALUES ($1, $2, $3, 50000, 'settled', $4)`, depositID, id, c.CardID, at)
		e.Ledger(id, "deposit", 50000, at, "deposit_id", depositID)
	}
	for i, daysAgo := range []int{95, 85, 75, 65, 45, 35} {
		betID := fmt.Sprintf("%s-bet-%d", id, i+1)
		at := Now.Add(-time.Duration(daysAgo) * day)
		e.Exec(
			`INSERT INTO bets (id, customer_id, stake_cents, status, placed_at) VALUES ($1, $2, 5000, 'settled', $3)`,
			betID,
			id,
			at,
		)
		e.Ledger(id, "stake", -5000, at, "bet_id", betID)
		if i%3 == 0 {
			e.Ledger(id, "winnings", 15000, at.Add(time.Hour), "bet_id", betID)
		}
	}
	for i, daysAgo := range []int{90, 55, 40} {
		payoutID := fmt.Sprintf("%s-payout-%d", id, i+1)
		at := Now.Add(-time.Duration(daysAgo) * day)
		e.Exec(
			`INSERT INTO payout_history (id, customer_id, payment_method_id, amount_cents, requested_at, paid_at)
			VALUES ($1, $2, $3, 20000, $4, $5)`,
			payoutID,
			id,
			c.CardID,
			at,
			at.Add(time.Hour),
		)
		e.Ledger(id, "withdrawal_reserve", -20000, at, "withdrawal_reference", payoutID)
	}
	e.SyncBalance(id)
	return c
}

// Ledger adds one entry. link names the column it references, such as "bet_id", or is "".
func (e *Env) Ledger(customerID, kind string, cents int64, at time.Time, link, linkValue string) {
	e.T.Helper()
	switch link {
	case "":
		e.Exec(
			`INSERT INTO ledger_entries (customer_id, kind, amount_cents, created_at) VALUES ($1, $2, $3, $4)`,
			customerID,
			kind,
			cents,
			at,
		)
	case "deposit_id", "bet_id", "bonus_id", "withdrawal_reference":
		e.Exec(fmt.Sprintf(`INSERT INTO ledger_entries (customer_id, kind, amount_cents, %s, created_at)
			VALUES ($1, $2, $3, $4, $5)`, link), customerID, kind, cents, linkValue, at)
	default:
		e.T.Fatalf("unknown ledger link %q", link)
	}
}

// SyncBalance sets the stored balance to the ledger total, as a healthy wallet would.
func (e *Env) SyncBalance(customerID string) {
	e.Exec(
		`UPDATE customers SET balance_cents = (SELECT coalesce(sum(amount_cents), 0) FROM ledger_entries WHERE customer_id = $1) WHERE id = $1`,
		customerID,
	)
}

// Withdraw does what the operator's wallet does: reserve the funds, then submit for review.
func (e *Env) Withdraw(c Customer, cents int64) map[string]any {
	e.T.Helper()
	reference := "wd-" + uuid.NewString()[:8]
	e.Ledger(c.ID, "withdrawal_reserve", -cents, e.Clock.Now(), "withdrawal_reference", reference)
	e.Exec(`UPDATE customers SET balance_cents = balance_cents - $2 WHERE id = $1`, c.ID, cents)
	response := e.Submit(map[string]any{
		"external_reference": reference, "customer_id": c.ID, "payout_method_id": c.CardID,
		"amount_cents": cents, "currency": "USD",
	}, uuid.NewString())
	if response.Status != http.StatusCreated {
		e.T.Fatalf("submit withdrawal: %d %s", response.Status, response.Body)
	}
	return response.JSON(e.T)
}

func (e *Env) Submit(body map[string]any, idempotencyKey string) Response {
	e.T.Helper()
	return e.Call(Platform, http.MethodPost, "/withdrawals", body, "Idempotency-Key", idempotencyKey)
}

// Investigation is the reviewer-grade view of a withdrawal, fetched as the ops admin.
func (e *Env) Investigation(id any) map[string]any {
	e.T.Helper()
	response := e.Call(OpsAdmin, http.MethodGet, fmt.Sprintf("/ops/withdrawals/%v", id), nil)
	if response.Status != http.StatusOK {
		e.T.Fatalf("get investigation: %d %s", response.Status, response.Body)
	}
	return response.JSON(e.T)
}

// Recommendation returns the latest recommendation's outcome and every reason code on it.
func (e *Env) Recommendation(id any) (string, []string) {
	e.T.Helper()
	recommendation := e.Investigation(id)["recommendation"].(map[string]any)
	var codes []string
	for _, check := range recommendation["checks"].([]any) {
		for _, reason := range check.(map[string]any)["reasons"].([]any) {
			codes = append(codes, reason.(map[string]any)["code"].(string))
		}
	}
	return recommendation["outcome"].(string), codes
}

func (e *Env) RecommendationID(id any) float64 {
	return e.Investigation(id)["recommendation"].(map[string]any)["id"].(float64)
}

// Claim and Decide act as a reviewer.
func (e *Env) Claim(reviewer string, id any) Response {
	return e.Call(reviewer, http.MethodPost, fmt.Sprintf("/reviewer/withdrawals/%v/claim", id), nil)
}

func (e *Env) Decide(reviewer string, id any, outcome string, note string) Response {
	body := map[string]any{"outcome": outcome, "recommendation_id": e.RecommendationID(id)}
	if note != "" {
		body["note"] = note
	}
	return e.Call(reviewer, http.MethodPost, fmt.Sprintf("/reviewer/withdrawals/%v/decision", id), body)
}

// Approved submits a clean withdrawal and has reviewer-1 approve it.
func (e *Env) Approved(c Customer, cents int64) string {
	e.T.Helper()
	id := e.Withdraw(c, cents)["id"].(string)
	if response := e.Claim(Reviewer, id); response.Status != http.StatusOK {
		e.T.Fatalf("claim: %d %s", response.Status, response.Body)
	}
	if response := e.Decide(Reviewer, id, "approve", ""); response.Status != http.StatusOK {
		e.T.Fatalf("approve: %d %s", response.Status, response.Body)
	}
	return id
}

func (e *Env) Status(id any) string {
	e.T.Helper()
	return e.Scalar(`SELECT status FROM cases WHERE id = $1`, id).(string)
}
