package httpapi_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/testkit"
)

// openAlert inserts an alert case directly: alert intake arrives in step 6, but the shared case
// engine must already handle any type.
func openAlert(env *testkit.Env, customerID string, openedAt time.Time) string {
	id := uuid.NewString()
	env.Exec(`INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
		VALUES ($1, 'alert', $2, 'open', 'platform-wallet', $3, $3)`, id, customerID, openedAt)
	return id
}

func caseIDs(t *testing.T, response testkit.Response) []string {
	t.Helper()
	if response.Status != http.StatusOK {
		t.Fatalf("list cases: %d %s", response.Status, response.Body)
	}
	var ids []string
	for _, row := range response.List(t) {
		ids = append(ids, row["id"].(string))
	}
	return ids
}

func TestTheUnifiedQueueListsEveryCaseTypeLongestWaitingFirst(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	alert := openAlert(env, "c1", testkit.Now.Add(-48*time.Hour))
	withdrawal := env.Withdraw(c, 20000)["id"].(string)

	if ids := caseIDs(t, env.Call(testkit.OpsAdmin, http.MethodGet, "/cases", nil)); len(ids) != 2 || ids[0] != alert || ids[1] != withdrawal {
		t.Fatalf("queue = %v, want the older alert, then the withdrawal", ids)
	}
	if ids := caseIDs(t, env.Call(testkit.OpsAdmin, http.MethodGet, "/cases?case_type=withdrawal", nil)); len(ids) != 1 || ids[0] != withdrawal {
		t.Fatalf("withdrawals only = %v", ids)
	}
	row := env.Call(testkit.OpsAdmin, http.MethodGet, "/cases?case_type=withdrawal", nil).List(t)[0]
	if row["recommendation"] != "approve" || row["amount_cents"] != float64(20000) || row["headline"] != nil {
		t.Fatalf("withdrawal row = %v", row)
	}
}

func TestAReviewerSeesUnclaimedCasesAndTheirOwnButNeverAColleagues(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	mine := openAlert(env, "c1", testkit.Now.Add(-3*time.Hour))
	theirs := openAlert(env, "c1", testkit.Now.Add(-2*time.Hour))
	unclaimed := openAlert(env, "c1", testkit.Now.Add(-time.Hour))
	env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+mine+"/claim", nil)
	env.Call(testkit.Reviewer2, http.MethodPost, "/cases/"+theirs+"/claim", nil)

	ids := caseIDs(t, env.Call(testkit.Reviewer, http.MethodGet, "/cases", nil))
	if len(ids) != 2 || ids[0] != mine || ids[1] != unclaimed {
		t.Fatalf("reviewer-1 sees %v, want only their own and the unclaimed one", ids)
	}
	if response := env.Call(testkit.Reviewer, http.MethodGet, "/cases/"+theirs, nil); response.Status != http.StatusNotFound {
		t.Fatalf("a colleague's case: %d, want 404", response.Status)
	}
	if response := env.Call(testkit.Support, http.MethodGet, "/cases", nil); response.Status != http.StatusForbidden {
		t.Fatalf("support: %d, want 403", response.Status)
	}
}

func TestAnyCaseTypeIsClaimedByItsOwnClaimMoveAndAudited(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	alert := openAlert(env, "c1", testkit.Now)

	response := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+alert+"/claim", nil)
	claimed := response.JSON(t)["case"].(map[string]any)
	if response.Status != http.StatusOK || claimed["status"] != "triaging" || claimed["assignee_id"] != testkit.Reviewer {
		t.Fatalf("claim: %d %s", response.Status, response.Body)
	}
	if events := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'claimed'`, alert); events != int64(1) {
		t.Fatalf("%v claim events, want 1", events)
	}
	if again := env.Call(testkit.Reviewer2, http.MethodPost, "/cases/"+alert+"/claim", nil); !slices.Contains(again.ErrorCodes(t), "not_claimable") {
		t.Fatalf("second claim: %d %s, want 409 not_claimable", again.Status, again.Body)
	}
}

func TestAWithdrawalClaimedAsACaseIsInvestigatedLikeOnTheDesk(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"].(string)
	response := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+id+"/claim", nil)
	body := response.JSON(t)
	if response.Status != http.StatusOK || body["case"].(map[string]any)["status"] != "claimed" || body["withdrawal"] == nil {
		t.Fatalf("claim: %d %s", response.Status, response.Body)
	}
}

func TestTwoReviewersRacingToClaimOneCaseProduceOneOwner(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	alert := openAlert(env, "c1", testkit.Now)
	statuses := make([]int, 2)
	var wg sync.WaitGroup
	for i, reviewer := range []string{testkit.Reviewer, testkit.Reviewer2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i] = env.Call(reviewer, http.MethodPost, "/cases/"+alert+"/claim", nil).Status
		}()
	}
	wg.Wait()
	slices.Sort(statuses)
	if statuses[0] != http.StatusOK || statuses[1] != http.StatusConflict {
		t.Fatalf("statuses %v, want one 200 and one 409", statuses)
	}
	if events := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'claimed'`, alert); events != int64(1) {
		t.Fatalf("%v claim events, want 1", events)
	}
}

func TestEveryCaseTypeFollowsOnlyItsOwnStateMachine(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	// For each type: its first status, and a move its graph doesn't have.
	types := []struct{ caseType, initial, skipTo string }{
		{"withdrawal", "received", "approved"},
		{"chargeback", "declined", "resolved"},
		{"decline", "declined", "written_off"},
		{"alert", "open", "actioned"},
		{"account_action", "proposed", "applied"},
		{"document_request", "requested", "accepted"},
		{"trade_review", "opened", "decided"},
	}
	for _, ct := range types {
		t.Run(ct.caseType, func(t *testing.T) {
			mustRefuse(t, env.TryExec(`INSERT INTO cases (id, case_type, customer_id, status, assignee_id, created_by, opened_at, status_changed_at)
				VALUES (gen_random_uuid(), $1, 'c1', $2, 'reviewer-1', 'platform-wallet', now(), now())`, ct.caseType, ct.skipTo),
				"must start "+ct.initial)
			id := uuid.NewString()
			env.Exec(`INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
				VALUES ($1, $2, 'c1', $3, 'platform-wallet', now(), now())`, id, ct.caseType, ct.initial)
			mustRefuse(t, env.TryExec(`UPDATE cases SET status = $2, assignee_id = 'reviewer-1' WHERE id = $1`, id, ct.skipTo),
				"cannot move from "+ct.initial+" to "+ct.skipTo)
		})
	}
	mustRefuse(t, env.TryExec(`INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
		VALUES (gen_random_uuid(), 'alert', 'nobody', 'open', 'platform-wallet', now(), now())`), "foreign key")
}

func TestTheStateMachinesCannotBeRewritten(t *testing.T) {
	env := testkit.New(t)
	for _, attack := range []string{
		`UPDATE case_transitions SET to_status = 'approved' WHERE case_type = 'withdrawal' AND from_status = 'queued'`,
		`DELETE FROM case_transitions WHERE case_type = 'withdrawal'`,
		`UPDATE case_statuses SET needs_assignee = false`,
		`UPDATE case_types SET initial_status = 'approved' WHERE case_type = 'withdrawal'`,
	} {
		mustRefuse(t, env.TryExec(attack), "append-only")
	}
}

func TestNoDecisionWhileACaseIsOnHold(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"].(string)
	env.Claim(testkit.Reviewer, id)
	if response := env.Call(testkit.Reviewer, http.MethodPost, "/reviewer/withdrawals/"+id+"/hold", map[string]any{"note": "Waiting on the bank"}); response.Status != http.StatusOK {
		t.Fatalf("hold: %d %s", response.Status, response.Body)
	}
	// Even the case's own reviewer can't record a decision until they release the hold.
	mustRefuse(t, env.TryExec(`INSERT INTO decisions (case_id, outcome, recommendation_id, overrode, decided_by, decided_at)
		SELECT $1, 'approve', id, false, 'reviewer-1', now() FROM recommendations WHERE case_id = $1 ORDER BY id DESC LIMIT 1`, id),
		"only while it is open to decision")
}

func TestAReviewerSeesAnUnclaimedWithdrawalsEvidenceOnlyAfterClaimingIt(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"].(string)
	before := env.Call(testkit.Reviewer, http.MethodGet, "/cases/"+id, nil)
	if before.Status != http.StatusOK || before.JSON(t)["withdrawal"] != nil {
		t.Fatalf("before claiming: %d %s, want the case without its investigation", before.Status, before.Body)
	}
	env.Claim(testkit.Reviewer, id)
	if after := env.Call(testkit.Reviewer, http.MethodGet, "/cases/"+id, nil); after.JSON(t)["withdrawal"] == nil {
		t.Fatalf("after claiming: %s, want the investigation", after.Body)
	}
}
