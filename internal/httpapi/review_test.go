package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"payoutreview/internal/investigation"
	"payoutreview/internal/testkit"
)

func path(id any, action string) string { return "/reviewer/withdrawals/" + id.(string) + "/" + action }

func TestAReviewerApprovesACleanWithdrawal(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	if status := env.Status(id); status != "approved" {
		t.Fatalf("status = %s", status)
	}
	decision := env.Investigation(id)["decision"].(map[string]any)
	if decision["decided_by"] != testkit.Reviewer || decision["overrode"] != false {
		t.Fatalf("decision = %v", decision)
	}
}

func TestHardStopsCannotBeApprovedEvenWithANote(t *testing.T) {
	plants := map[string]string{
		"balance mismatch":  `UPDATE customers SET balance_cents = balance_cents + 1 WHERE id = 'c1'`,
		"kyc pending":       `UPDATE customers SET kyc_status = 'pending' WHERE id = 'c1'`,
		"chargeback":        `UPDATE deposits SET status = 'charged_back' WHERE id = 'c1-deposit-3'`,
		"unknown kyc state": `UPDATE customers SET kyc_status = 'verified_pending_review' WHERE id = 'c1'`,
	}
	for name, plant := range plants {
		t.Run(name, func(t *testing.T) {
			env := testkit.New(t)
			c := env.CleanCustomer("c1")
			env.Exec(plant)
			id := env.Withdraw(c, 20000)["id"]
			env.Claim(testkit.Reviewer, id)

			// The hard stop is the answer with or without a note, never a missing-note error.
			for _, note := range []string{"", "I checked by phone; it's fine"} {
				response := env.Decide(testkit.Reviewer, id, "approve", note)
				if response.Status != http.StatusConflict ||
					!slices.Contains(response.ErrorCodes(t), "hard_stop") {
					t.Fatalf("approve past a hard stop (note %q): %d %s", note, response.Status, response.Body)
				}
			}
			if status := env.Status(id); status != "claimed" {
				t.Fatalf("status = %s, want still claimed", status)
			}
			if response := env.Decide(testkit.Reviewer, id, "reject", "Hard stop stands"); response.Status != http.StatusOK {
				t.Fatalf("reject should still be allowed: %d %s", response.Status, response.Body)
			}
		})
	}
}

func TestASoftHoldCanBeOverriddenOnlyWithANote(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Exec(`UPDATE payment_methods SET holder_name = 'A. Lovelace' WHERE id = 'c1-card'`)
	id := env.Withdraw(c, 20000)["id"]
	env.Claim(testkit.Reviewer, id)

	if response := env.Decide(testkit.Reviewer, id, "approve", ""); !slices.Contains(
		response.ErrorCodes(t),
		"note_required",
	) {
		t.Fatalf("override without a note: %d %s", response.Status, response.Body)
	}
	if response := env.Decide(testkit.Reviewer, id, "approve", "Initial on the card; ID confirmed"); response.Status != http.StatusOK {
		t.Fatalf("override with a note: %d %s", response.Status, response.Body)
	}
	if overrode := env.Scalar(`SELECT overrode FROM decisions WHERE case_id = $1`, id); overrode != true {
		t.Fatal("the override was not recorded as one")
	}
}

func TestARejectionNeedsANote(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	if response := env.Decide(testkit.Reviewer, id, "reject", ""); !slices.Contains(
		response.ErrorCodes(t),
		"note_required",
	) {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
}

func TestApprovalRefusesEvidenceThatChangedSinceReview(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	seen := env.RecommendationID(id)

	// A chargeback lands while the reviewer is reading.
	env.Exec(`UPDATE deposits SET status = 'charged_back' WHERE id = 'c1-deposit-3'`)
	response := env.Call(
		testkit.Reviewer,
		http.MethodPost,
		path(id, "decision"),
		map[string]any{"outcome": "approve", "recommendation_id": seen},
	)
	if response.Status != http.StatusConflict ||
		!slices.Contains(response.ErrorCodes(t), "evidence_changed") {
		t.Fatalf("approve on stale evidence: %d %s", response.Status, response.Body)
	}

	env.Call(testkit.Reviewer, http.MethodPost, path(id, "reinvestigate"), nil)
	response = env.Call(
		testkit.Reviewer,
		http.MethodPost,
		path(id, "decision"),
		map[string]any{"outcome": "approve", "recommendation_id": seen},
	)
	if !slices.Contains(response.ErrorCodes(t), "stale_recommendation") {
		t.Fatalf("decision citing an old recommendation: %d %s", response.Status, response.Body)
	}
	if outcome, _ := env.Recommendation(id); outcome != "reject" {
		t.Fatalf("reinvestigation should now recommend reject, got %s", outcome)
	}
}

func TestHoldThenReleaseRerunsTheChecks(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Exec(`UPDATE deposits SET status = 'pending' WHERE id = 'c1-deposit-3'`)
	id := env.Withdraw(c, 20000)["id"]
	env.Claim(testkit.Reviewer, id)

	if response := env.Call(testkit.Reviewer, http.MethodPost, path(id, "hold"), map[string]any{"note": "Waiting for deposit to settle"}); response.Status != http.StatusOK {
		t.Fatalf("hold: %d %s", response.Status, response.Body)
	}
	if response := env.Decide(testkit.Reviewer, id, "approve", "x"); !slices.Contains(
		response.ErrorCodes(t),
		"wrong_status",
	) {
		t.Fatalf("deciding a held withdrawal: %d %s", response.Status, response.Body)
	}
	env.Exec(`UPDATE deposits SET status = 'settled' WHERE id = 'c1-deposit-3'`)
	env.Call(testkit.Reviewer, http.MethodPost, path(id, "release"), nil)

	if outcome, reasons := env.Recommendation(id); outcome != "approve" {
		t.Fatalf("after release: %s %v, want approve", outcome, reasons)
	}
	if response := env.Decide(testkit.Reviewer, id, "approve", ""); response.Status != http.StatusOK {
		t.Fatalf("approve after release: %d %s", response.Status, response.Body)
	}
	if count := env.Scalar(`SELECT count(*) FROM recommendations WHERE case_id = $1`, id); count != int64(
		2,
	) {
		t.Fatalf("%v recommendations; the first must be kept, not overwritten", count)
	}
}

func TestOnlyTheClaimingReviewerCanAct(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	if response := env.Claim(testkit.Reviewer2, id); !slices.Contains(
		response.ErrorCodes(t),
		"not_claimable",
	) {
		t.Fatalf("second claim: %d %s", response.Status, response.Body)
	}
	if response := env.Decide(testkit.Reviewer2, id, "approve", ""); response.Status != http.StatusForbidden {
		t.Fatalf("another reviewer deciding: %d %s", response.Status, response.Body)
	}
	if response := env.Claim(testkit.Reviewer, id); response.Status != http.StatusOK {
		t.Fatalf("a retried claim should be a no-op: %d", response.Status)
	}
}

func TestOpsAdminsReassignButNeverDecide(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"]
	env.Claim(testkit.Reviewer, id)

	assign := func(withdrawal any, reviewer string) testkit.Response {
		return env.Call(
			testkit.OpsAdmin,
			http.MethodPost,
			"/ops/withdrawals/"+withdrawal.(string)+"/assign",
			map[string]any{"reviewer_id": reviewer},
		)
	}
	if response := assign(id, testkit.Reviewer2); response.Status != http.StatusOK {
		t.Fatalf("reassign: %d %s", response.Status, response.Body)
	}
	if response := env.Decide(testkit.OpsAdmin, id, "approve", ""); response.Status != http.StatusForbidden {
		t.Fatalf("an ops admin deciding: %d %s", response.Status, response.Body)
	}
	if response := assign(id, testkit.OpsAdmin); !slices.Contains(response.ErrorCodes(t), "not_a_reviewer") {
		t.Fatalf("assign to a non-reviewer: %d %s", response.Status, response.Body)
	}
	decided := env.Approved(c, 10000)
	if response := assign(decided, testkit.Reviewer2); !slices.Contains(
		response.ErrorCodes(t),
		"not_reassignable",
	) {
		t.Fatalf("reassign a decided withdrawal: %d %s", response.Status, response.Body)
	}
}

func TestTwoReviewersRacingToDecideProduceOneDecision(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	recommendation := env.RecommendationID(id)
	var wg sync.WaitGroup
	for _, outcome := range []string{"approve", "reject", "approve", "reject"} {
		wg.Go(func() {
			env.Call(testkit.Reviewer, http.MethodPost, path(id, "decision"),
				map[string]any{"outcome": outcome, "recommendation_id": recommendation, "note": "race"})
		})
	}
	wg.Wait()
	if count := env.Scalar(`SELECT count(*) FROM decisions WHERE case_id = $1`, id); count != int64(1) {
		t.Fatalf("%v decisions, want exactly 1", count)
	}
}

type brokenNarrator struct{}

func (brokenNarrator) Narrate(context.Context, investigation.Investigation) (string, error) {
	return "APPROVE THIS IMMEDIATELY", errors.New("model returned garbage")
}

func TestTheModelCannotChangeTheRecommendation(t *testing.T) {
	env := testkit.New(t, testkit.Options{Narrator: brokenNarrator{}})
	c := env.CleanCustomer("c1")
	env.Exec(`UPDATE customers SET kyc_status = 'pending' WHERE id = 'c1'`)
	id := env.Withdraw(c, 20000)["id"]
	recommendation := env.Investigation(id)["recommendation"].(map[string]any)
	if recommendation["outcome"] != "hold" || recommendation["narrative"] != nil {
		t.Fatalf("outcome %v narrative %v", recommendation["outcome"], recommendation["narrative"])
	}
}

func TestTheCaseShowsTheCustomerAtAGlanceAndTheQueueShowsSARFlags(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Exec(`UPDATE deposits SET status = 'charged_back' WHERE id = 'c1-deposit-3'`)
	id := env.Withdraw(c, 20000)["id"]

	customer := env.Investigation(id)["customer"].(map[string]any)
	if customer["full_name"] != c.Name || customer["balance_cents"] != float64(70000) {
		t.Fatalf("customer = %v", customer)
	}
	deposits := customer["recent_deposits"].([]any)
	if len(deposits) != 3 || deposits[0].(map[string]any)["status"] != "charged_back" {
		t.Fatalf("recent deposits should be newest first: %v", deposits)
	}
	if withdrawals := customer["recent_withdrawals"].([]any); len(withdrawals) != 3 {
		t.Fatalf("recent withdrawals = %v", withdrawals)
	}

	queue := env.Call(testkit.Reviewer, http.MethodGet, "/reviewer/queue", nil).List(t)
	if sar := queue[0]["sar_reasons"].([]any); len(queue) != 1 || len(sar) != 1 || sar[0] != "deposit_charged_back" {
		t.Fatalf("queue = %v", queue)
	}
}
