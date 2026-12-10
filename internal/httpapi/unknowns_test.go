package httpapi_test

import (
	"net/http"
	"testing"
	"time"

	"payoutreview/internal/testkit"
)

// Many withdrawals held by the same unrecognised word are one cause, not many: the queue groups
// them, and each case shows when the word was first seen, how many others carry it, and the
// record's previous status.
func TestUnrecognisedValuesAreGroupedByCauseWithEvidence(t *testing.T) {
	env := testkit.New(t)
	var ids []string
	for _, id := range []string{"c1", "c2", "c3"} {
		c := env.CleanCustomer(id)
		env.Exec(`INSERT INTO status_history (customer_id, subject, subject_id, status, since) VALUES ($1, 'bet', $2, 'settled', $3)`,
			id, id+"-bet-1", testkit.Now.Add(-48*time.Hour))
		env.Exec(`INSERT INTO status_history (customer_id, subject, subject_id, status, since) VALUES ($1, 'bet', $2, 'graded', $3)`,
			id, id+"-bet-1", testkit.Now.Add(-time.Hour))
		env.Exec(`UPDATE bets SET status = 'graded' WHERE id = $1`, id+"-bet-1")
		ids = append(ids, env.Withdraw(c, 5000)["id"].(string))
	}
	causes := env.Call(testkit.OpsAdmin, http.MethodGet, "/unrecognized", nil).JSON(t)["causes"].([]any)
	if len(causes) != 1 {
		t.Fatalf("%d causes for one word, want 1: %v", len(causes), causes)
	}
	cause := causes[0].(map[string]any)
	if cause["field"] != "bet status" || cause["value"] != "graded" || cause["cases"] != float64(3) || len(cause["case_ids"].([]any)) != 3 {
		t.Fatalf("cause %v", cause)
	}
	env.Call(testkit.Reviewer, http.MethodPost, "/reviewer/withdrawals/"+ids[0]+"/claim", nil)
	items := env.Call(testkit.Reviewer, http.MethodGet, "/cases/"+ids[0]+"/unrecognized", nil).JSON(t)["items"].([]any)
	e := items[0].(map[string]any)
	first, _ := time.Parse(time.RFC3339, e["first_seen"].(string))
	if e["record"] != "bet:c1-bet-1" || e["other_cases"] != float64(2) || e["previous_status"] != "settled" || !first.Equal(testkit.Now.Add(-time.Hour)) {
		t.Fatalf("evidence %v", e)
	}
	if r := env.Call(testkit.Reviewer2, http.MethodGet, "/cases/"+ids[0]+"/unrecognized", nil); r.Status != http.StatusNotFound && r.Status != http.StatusForbidden {
		t.Fatalf("another reviewer read it: %d", r.Status)
	}
}
