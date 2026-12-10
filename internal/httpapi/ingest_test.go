package httpapi_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/testkit"
)

const day = 24 * time.Hour

// snapshot is the clean customer from testkit.CleanCustomer, sent the way an operator would,
// plus the reserve for one $200 withdrawal "wd-1" and a matching balance.
func snapshot(id string) map[string]any {
	at := func(daysAgo int) string { return testkit.Now.Add(-time.Duration(daysAgo) * day).Format(time.RFC3339) }
	card := id + "-card"
	var deposits, bets, payouts, ledger []map[string]any
	entry := func(kind string, cents int, when string, link ...string) {
		row := map[string]any{"id": fmt.Sprintf("%s-ledger-%d", id, len(ledger)+1), "kind": kind, "amount_cents": cents, "created_at": when}
		if len(link) == 2 {
			row[link[0]] = link[1]
		}
		ledger = append(ledger, row)
	}
	for i, daysAgo := range []int{100, 60, 30} {
		depositID := fmt.Sprintf("%s-deposit-%d", id, i+1)
		deposits = append(deposits, map[string]any{
			"id": depositID, "payment_method_id": card, "amount_cents": 50000, "status": "settled", "created_at": at(daysAgo),
		})
		entry("deposit", 50000, at(daysAgo), "deposit_id", depositID)
	}
	for i, daysAgo := range []int{95, 85, 75, 65, 45, 35} {
		betID := fmt.Sprintf("%s-bet-%d", id, i+1)
		bets = append(bets, map[string]any{"id": betID, "stake_cents": 5000, "status": "settled", "placed_at": at(daysAgo)})
		entry("stake", -5000, at(daysAgo), "bet_id", betID)
		if i%3 == 0 {
			entry("winnings", 15000, at(daysAgo), "bet_id", betID)
		}
	}
	for i, daysAgo := range []int{90, 55, 40} {
		payoutID := fmt.Sprintf("%s-payout-%d", id, i+1)
		payouts = append(payouts, map[string]any{
			"id": payoutID, "payment_method_id": card, "amount_cents": 20000, "requested_at": at(daysAgo), "paid_at": at(daysAgo),
		})
		entry("withdrawal_reserve", -20000, at(daysAgo), "withdrawal_reference", payoutID)
	}
	entry("withdrawal_reserve", -20000, at(0), "withdrawal_reference", "wd-1")
	return map[string]any{
		"full_name": "Ada Lovelace", "kyc_status": "verified", "account_status": "active",
		"balance_cents": 70000, "created_at": at(365), "login_id": "user-" + id,
		"payment_methods": []map[string]any{{
			"id": card, "kind": "card", "holder_name": "Ada Lovelace", "holder_type": "individual",
			"fingerprint": id + "-fingerprint", "ownership_verified": true, "created_at": at(200),
		}},
		"device_ids": []string{id + "-device"}, "deposits": deposits, "bets": bets,
		"bonuses": []map[string]any{}, "risk_alerts": []map[string]any{},
		"payout_history": payouts, "ledger_entries": ledger,
	}
}

func ingest(env *testkit.Env, id string, body map[string]any) testkit.Response {
	return env.Call(testkit.Platform, http.MethodPut, "/ingest/customers/"+id, body)
}

func submitAfterIngest(t *testing.T, env *testkit.Env, id string) string {
	t.Helper()
	response := env.Submit(map[string]any{
		"external_reference": "wd-1", "customer_id": id, "payout_method_id": id + "-card",
		"amount_cents": 20000, "currency": "USD",
	}, uuid.NewString())
	if response.Status != http.StatusCreated {
		t.Fatalf("submit: %d %s", response.Status, response.Body)
	}
	return response.JSON(t)["id"].(string)
}

func TestACustomerSentThroughIngestIsWhatTheChecksJudge(t *testing.T) {
	env := testkit.New(t)
	if response := ingest(env, "c1", snapshot("c1")); response.Status != http.StatusOK {
		t.Fatalf("ingest: %d %s", response.Status, response.Body)
	}
	outcome, reasons := env.Recommendation(submitAfterIngest(t, env, "c1"))
	if outcome != "approve" || len(reasons) != 0 {
		t.Fatalf("got %s %v, want approve with no reasons", outcome, reasons)
	}
	// The login lets the customer see their own withdrawal.
	if response := env.Call("user-c1", http.MethodGet, "/customer/withdrawals", nil); len(response.List(t)) != 1 {
		t.Fatalf("customer sees %s", response.Body)
	}
}

func TestResendingASnapshotChangesNothingButIsRecorded(t *testing.T) {
	env := testkit.New(t)
	ingest(env, "c1", snapshot("c1"))
	before := env.Scalar(`SELECT count(*) FROM ledger_entries`)
	if response := ingest(env, "c1", snapshot("c1")); response.Status != http.StatusOK {
		t.Fatalf("resend: %d %s", response.Status, response.Body)
	}
	if after := env.Scalar(`SELECT count(*) FROM ledger_entries`); after != before {
		t.Fatalf("ledger entries %v after a resend, want %v", after, before)
	}
	if events := env.Scalar(`SELECT count(*) FROM ingest_events WHERE customer_id = 'c1'`); events != int64(2) {
		t.Fatalf("%v ingest events, want 2", events)
	}
}

func TestAnUnfamiliarStatusIsStoredAsSentAndBlocksApproval(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	body["kyc_status"] = "manual_review_v2"
	if response := ingest(env, "c1", body); response.Status != http.StatusOK {
		t.Fatalf("ingest: %d %s", response.Status, response.Body)
	}
	outcome, reasons := env.Recommendation(submitAfterIngest(t, env, "c1"))
	if outcome == "approve" || !slices.Contains(reasons, "unrecognized_state") {
		t.Fatalf("got %s %v, want a block on the unknown KYC status", outcome, reasons)
	}
}

func TestASnapshotCannotTakeOverAnotherCustomersRecords(t *testing.T) {
	env := testkit.New(t)
	ingest(env, "c1", snapshot("c1"))
	thief := snapshot("c2")
	stolen := maps.Clone(thief["payment_methods"].([]map[string]any)[0])
	stolen["id"] = "c1-card" // c1's card record, claimed by c2.
	thief["payment_methods"] = append(thief["payment_methods"].([]map[string]any), stolen)

	response := ingest(env, "c2", thief)
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "belongs_to_another_customer") {
		t.Fatalf("got %d %s, want 409 belongs_to_another_customer", response.Status, response.Body)
	}
	if owner := env.Scalar(`SELECT customer_id FROM payment_methods WHERE id = 'c1-card'`); owner != "c1" {
		t.Fatalf("c1-card now belongs to %v", owner)
	}
	if exists := env.Scalar(`SELECT count(*) FROM customers WHERE id = 'c2'`); exists != int64(0) {
		t.Fatal("a refused snapshot left c2 partly written")
	}

	thief = snapshot("c2")
	thief["login_id"] = "user-c1"
	if response := ingest(env, "c2", thief); !slices.Contains(response.ErrorCodes(t), "login_taken") {
		t.Fatalf("got %d %s, want login_taken", response.Status, response.Body)
	}
	thief["login_id"] = testkit.OpsAdmin // A staff login can never become a customer's.
	if response := ingest(env, "c2", thief); !slices.Contains(response.ErrorCodes(t), "login_taken") {
		t.Fatalf("got %d %s, want login_taken", response.Status, response.Body)
	}
}

func TestALedgerEntryCannotChangeOnceSent(t *testing.T) {
	env := testkit.New(t)
	ingest(env, "c1", snapshot("c1"))
	changed := snapshot("c1")
	changed["ledger_entries"].([]map[string]any)[0]["amount_cents"] = 5000000 // A $500 deposit becomes $50,000.

	response := ingest(env, "c1", changed)
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "ledger_entry_changed") {
		t.Fatalf("got %d %s, want 409 ledger_entry_changed", response.Status, response.Body)
	}
	if amount := env.Scalar(`SELECT amount_cents FROM ledger_entries WHERE external_id = 'c1-ledger-1'`); amount != int64(50000) {
		t.Fatalf("stored amount is now %v", amount)
	}
}

func TestEveryLinkMustPointAtThisCustomersOwnRows(t *testing.T) {
	env := testkit.New(t)
	ingest(env, "c1", snapshot("c1"))
	body := snapshot("c2")
	body["deposits"].([]map[string]any)[0]["payment_method_id"] = "c1-card"
	body["ledger_entries"].([]map[string]any)[0]["deposit_id"] = "c1-deposit-1"

	response := ingest(env, "c2", body)
	codes := response.ErrorCodes(t)
	if response.Status != http.StatusUnprocessableEntity || !slices.Contains(codes, "unknown_reference") {
		t.Fatalf("got %d %v, want 422 unknown_reference", response.Status, codes)
	}
	body["ledger_entries"].([]map[string]any)[0]["deposit_id"] = "c2-deposit-1"
	response = ingest(env, "c2", body)
	if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "unknown_payment_method") {
		t.Fatalf("got %d %s, want 422 unknown_payment_method", response.Status, response.Body)
	}
}

func TestOnlyTheOperatorsPlatformMayIngest(t *testing.T) {
	env := testkit.New(t)
	for _, user := range []string{testkit.Reviewer, testkit.OpsAdmin, testkit.Compliance, testkit.Support} {
		if response := env.Call(user, http.MethodPut, "/ingest/customers/c1", snapshot("c1")); response.Status != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", user, response.Status)
		}
	}
}

func TestTheIngestRecordCannotBeRewritten(t *testing.T) {
	env := testkit.New(t)
	ingest(env, "c1", snapshot("c1"))
	mustRefuse(t, env.TryExec(`UPDATE ingest_events SET actor_id = 'ops-admin'`), "append-only")
	mustRefuse(t, env.TryExec(`DELETE FROM ingest_events`), "append-only")
	mustRefuse(t, env.TryExec(`TRUNCATE ingest_events`), "append-only")
}

// A fix arriving upstream clears the hold without anyone pressing anything: a changed snapshot
// re-runs the customer's open withdrawals, and resending the same snapshot re-runs nothing.
func TestAFixedSnapshotRechecksTheCustomersOpenWithdrawals(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	body["kyc_status"] = "pending"
	ingest(env, "c1", body)
	id := submitAfterIngest(t, env, "c1")
	if outcome, reasons := env.Recommendation(id); outcome == "approve" || !slices.Contains(reasons, "kyc_not_verified") {
		t.Fatalf("got %s %v, want a hold on pending KYC", outcome, reasons)
	}

	verified := snapshot("c1")
	if response := ingest(env, "c1", verified); response.Status != http.StatusOK {
		t.Fatalf("ingest: %d %s", response.Status, response.Body)
	}
	if outcome, reasons := env.Recommendation(id); outcome != "approve" || len(reasons) != 0 {
		t.Fatalf("after the fix got %s %v, want approve", outcome, reasons)
	}

	before := env.Scalar(`SELECT count(*) FROM recommendations WHERE case_id = $1`, id)
	ingest(env, "c1", snapshot("c1"))
	if after := env.Scalar(`SELECT count(*) FROM recommendations WHERE case_id = $1`, id); after != before {
		t.Fatalf("%v recommendations after a resend, want %v", after, before)
	}
}
