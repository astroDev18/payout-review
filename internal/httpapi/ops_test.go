package httpapi_test

import (
	"net/http"
	"testing"
	"time"

	"payoutreview/internal/testkit"
)

func TestWorkloadShowsUnclaimedOverdueAndStaleClaims(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Withdraw(c, 10000)
	claimed := env.Withdraw(c, 10000)["id"]
	env.Claim(testkit.Reviewer, claimed)

	env.Clock.Advance(5 * time.Hour)
	env.Withdraw(c, 10000)
	workload := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/workload", nil).JSON(t)
	if workload["unclaimed"] != float64(2) || workload["overdue_unclaimed"] != float64(1) {
		t.Fatalf("workload = %v", workload)
	}
	reviewers := workload["reviewers"].([]any)
	load := reviewers[0].(map[string]any)
	if len(reviewers) != 1 || load["reviewer_id"] != testkit.Reviewer || load["stale_claims"] != float64(1) {
		t.Fatalf("reviewers = %v", reviewers)
	}
}

func TestShadowModeScoresHistoryWithoutWritingAnything(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	env.CleanCustomer("c2")
	env.Exec(`UPDATE customers SET kyc_status = 'pending' WHERE id = 'c2'`)
	for _, id := range []string{"c1", "c2"} {
		env.Ledger(id, "withdrawal_reserve", -20000, testkit.Now, "withdrawal_reference", "hist-"+id)
		env.SyncBalance(id)
	}
	item := func(customer, human string) map[string]any {
		return map[string]any{
			"external_reference": "hist-" + customer, "customer_id": customer, "payout_method_id": customer + "-card",
			"amount_cents": 20000, "requested_at": testkit.Now.Format(time.RFC3339), "human_decision": human,
		}
	}
	before := env.Scalar(`SELECT count(*) FROM recommendations`)
	response := env.Call(testkit.OpsAdmin, http.MethodPost, "/ops/shadow-runs", map[string]any{
		"items": []any{
			item("c1", "approve"),
			item("c2", "approve"),
		}, // A human approved an unverified customer.
	})
	report := response.JSON(t)
	if report["scored"] != float64(2) || report["agreed"] != float64(1) || report["service_stricter"] != float64(1) ||
		report["service_looser"] != float64(0) ||
		report["agreement_percent"] != "50.0%" {
		t.Fatalf("report = %s", response.Body)
	}
	if after := env.Scalar(`SELECT count(*) FROM recommendations`); after != before {
		t.Fatal("shadow mode wrote recommendations")
	}
}
