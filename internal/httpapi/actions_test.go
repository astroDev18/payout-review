package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/actions"
	"payoutreview/internal/domain"
	"payoutreview/internal/testkit"
)

// propose proposes an action from a case and returns the response's JSON.
func propose(env *testkit.Env, user, fromCase string, body map[string]any) (int, map[string]any) {
	env.T.Helper()
	response := env.Call(user, http.MethodPost, "/cases/"+fromCase+"/account-actions", body)
	return response.Status, response.JSON(env.T)
}

func proposed(env *testkit.Env, user, fromCase string, body map[string]any) string {
	env.T.Helper()
	status, out := propose(env, user, fromCase, body)
	if status != http.StatusCreated {
		env.T.Fatalf("propose: %d %v", status, out)
	}
	return out["action_id"].(string)
}

func action(env *testkit.Env, user, id string) map[string]any {
	env.T.Helper()
	response := env.Call(user, http.MethodGet, "/account-actions/"+id, nil)
	if response.Status != http.StatusOK {
		env.T.Fatalf("get action: %d %s", response.Status, response.Body)
	}
	return response.JSON(env.T)
}

// approve claims and approves an action as the user, on the evidence they were shown.
func approve(env *testkit.Env, user, id string, note string) testkit.Response {
	env.T.Helper()
	if response := env.Call(user, http.MethodPost, "/account-actions/"+id+"/claim", nil); response.Status != http.StatusOK {
		return response
	}
	body := map[string]any{"outcome": "approve", "evidence_hash": action(env, user, id)["evidence_hash"]}
	if note != "" {
		body["note"] = note
	}
	return env.Call(user, http.MethodPost, "/account-actions/"+id+"/decision", body)
}

func simAccount(env *testkit.Env, customerID string) actions.Account {
	env.T.Helper()
	account, err := env.AdminSim.Account(context.Background(), customerID)
	if err != nil {
		env.T.Fatal(err)
	}
	return account
}

func restrictFrom(env *testkit.Env, c testkit.Customer) (string, string) {
	env.T.Helper()
	withdrawal := env.Withdraw(c, 20000)["id"].(string)
	id := proposed(env, testkit.Reviewer, withdrawal, map[string]any{"action": "restrict", "reason": "Ledger doesn't add up; stop payouts while finance checks."})
	return withdrawal, id
}

// The whole path: proposed from a case with its evidence copied, approved by someone else
// allowed to, and written back only after the approval committed.
func TestAnApprovedActionIsWrittenBackOnlyAfterApproval(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	withdrawal, id := restrictFrom(env, c)

	a := action(env, testkit.Reviewer2, id)
	if a["status"] != "proposed" || a["category"] != "standard" || a["proposed_from"] != withdrawal {
		t.Fatalf("proposed action %v", a)
	}
	if evidence := a["evidence"].(map[string]any); evidence["case_id"] != withdrawal || evidence["recommendation"] == nil {
		t.Fatalf("evidence not copied from the case: %v", evidence)
	}
	if links := env.Scalar(`SELECT count(*) FROM case_links WHERE case_id = $1 AND linked_case_id = $2 AND reason = 'proposed_from'`, id, withdrawal); links != int64(1) {
		t.Fatalf("links %v", links)
	}
	// The proposer can't approve their own proposal.
	if response := env.Call(testkit.Reviewer, http.MethodPost, "/account-actions/"+id+"/claim", nil); response.Status != http.StatusForbidden {
		t.Fatalf("proposer claimed: %d", response.Status)
	}
	// An approval on evidence other than what's on file is refused.
	env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/claim", nil)
	// Someone else allowed to approve is told who has it.
	if response := env.Call(testkit.OpsAdmin, http.MethodPost, "/account-actions/"+id+"/claim", nil); response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "already_claimed") {
		t.Fatalf("second claim: %d %s", response.Status, response.Body)
	}
	response := env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/decision", map[string]any{"outcome": "approve", "evidence_hash": "stale"})
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "evidence_changed") {
		t.Fatalf("approved on stale evidence: %d %s", response.Status, response.Body)
	}
	response = env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/decision", map[string]any{"outcome": "approve", "evidence_hash": a["evidence_hash"]})
	if response.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", response.Status, response.Body)
	}
	// Approved, not applied: the operator's admin hasn't been called yet.
	a = action(env, testkit.Reviewer2, id)
	if a["status"] != "approved" || a["applied"] != false || a["write_back_state"] != "pending" {
		t.Fatalf("after approval %v", a)
	}
	if account := simAccount(env, "c1"); account.Status != "active" {
		t.Fatalf("written back inside the approval: %v", account)
	}
	if done := env.DeliverWriteBacks(); done.Applied != 1 {
		t.Fatalf("delivered %+v", done)
	}
	if account := simAccount(env, "c1"); account.Status != "restricted" {
		t.Fatalf("admin after write-back %v", account)
	}
	a = action(env, testkit.Reviewer2, id)
	if a["status"] != "applied" || a["applied"] != true || a["write_back"].(map[string]any)["response"] == nil {
		t.Fatalf("after write-back %v", a)
	}
}

func TestRejectingAnActionNeedsANote(t *testing.T) {
	env := testkit.New(t)
	_, id := restrictFrom(env, env.CleanCustomer("c1"))
	env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/claim", nil)
	response := env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/decision", map[string]any{"outcome": "reject"})
	if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "note_required") {
		t.Fatalf("reject without a note: %d %s", response.Status, response.Body)
	}
	response = env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/decision", map[string]any{"outcome": "reject", "note": "The ledger gap is a known rounding issue."})
	if response.Status != http.StatusOK || action(env, testkit.Reviewer2, id)["status"] != "rejected" {
		t.Fatalf("reject: %d %s", response.Status, response.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM write_backs`); n != int64(0) {
		t.Fatalf("a rejected action has a write-back: %v", n)
	}
}

// Responsible-gaming and SAR actions need Compliance by name; nobody else, and nothing
// automated, can approve them.
func TestResponsibleGamingAndSARActionsNeedANamedApprover(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	withdrawal := env.Withdraw(c, 20000)["id"].(string)
	for _, flag := range []string{"self_excluded", "sar_watch"} {
		id := proposed(env, testkit.Reviewer, withdrawal, map[string]any{"action": "add_flag", "flag": flag, "reason": "Customer asked to be excluded."})
		a := action(env, testkit.OpsAdmin, id)
		if a["named_approver_required"] != true || !slices.Equal(toStrings(a["approver_roles"]), []string{"finance_compliance"}) {
			t.Fatalf("%s: %v", flag, a)
		}
		for _, user := range []string{testkit.Reviewer2, testkit.OpsAdmin} {
			if response := env.Call(user, http.MethodPost, "/account-actions/"+id+"/claim", nil); response.Status != http.StatusForbidden {
				t.Fatalf("%s claimed a %s action: %d", user, flag, response.Status)
			}
		}
		if response := approve(env, testkit.Compliance, id, ""); response.Status != http.StatusOK {
			t.Fatalf("compliance approve %s: %d %s", flag, response.Status, response.Body)
		}
	}
}

func toStrings(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	return out
}

// Two cases proposing opposite actions: the second is refused while the first is open, and
// the two are linked.
func TestAConflictingProposalIsRefusedAndLinked(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	_, first := restrictFrom(env, c)
	other := env.Withdraw(c, 10000)["id"].(string)
	status, out := propose(env, testkit.OpsAdmin, other, map[string]any{"action": "unrestrict", "reason": "Docs came in."})
	if status != http.StatusConflict || out["outcome"] != "refused" || out["conflicts_with"] != first {
		t.Fatalf("conflicting proposal: %d %v", status, out)
	}
	if n := env.Scalar(`SELECT count(*) FROM case_links WHERE case_id = $1 AND linked_case_id = $2 AND reason = 'conflicts_with'`, first, other); n != int64(1) {
		t.Fatalf("not linked: %v", n)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'action_refused'`, first); n != int64(1) {
		t.Fatalf("refusal not audited: %v", n)
	}
	if n := env.Scalar(`SELECT count(*) FROM account_actions`); n != int64(1) {
		t.Fatalf("the refused action was recorded: %v", n)
	}
}

func TestAnAccountAlreadyInThatStateIsRecordedAsSo(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	if err := env.AdminSim.Drift(context.Background(), "c1", "restricted"); err != nil {
		t.Fatal(err)
	}
	_, id := restrictFrom(env, c)
	approve(env, testkit.Reviewer2, id, "")
	env.DeliverWriteBacks()
	a := action(env, testkit.Reviewer2, id)
	if a["status"] != "applied" || a["write_back_state"] != "already_in_state" {
		t.Fatalf("%v", a)
	}
}

// Closed between approval and write-back: the adapter says so and a case is raised for ops.
// The approval stays; the action is not shown as applied.
func TestAClosedAccountRaisesACaseAndIsNotApplied(t *testing.T) {
	env := testkit.New(t)
	_, id := restrictFrom(env, env.CleanCustomer("c1"))
	approve(env, testkit.Reviewer2, id, "")
	if err := env.AdminSim.Close(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	env.DeliverWriteBacks()
	a := action(env, testkit.Reviewer2, id)
	if a["status"] != "approved" || a["applied"] != false || a["write_back_state"] != "customer_closed" || a["decided_by"] != testkit.Reviewer2 {
		t.Fatalf("%v", a)
	}
	failed := a["write_back"].(map[string]any)["failed_case_id"].(string)
	page := env.Call(testkit.OpsAdmin, http.MethodGet, "/write-back-failures/"+failed, nil).JSON(t)
	if page["case"].(map[string]any)["status"] != "open" || !strings.Contains(page["why"].(string), "closed") {
		t.Fatalf("failed case %v", page)
	}
}

// The admin times out: retried with backoff, then a "write-back failed" case. Nothing is
// assumed applied. Ops sends it again once the admin is back.
func TestATimingOutAdminIsRetriedThenBecomesACase(t *testing.T) {
	env := testkit.New(t)
	_, id := restrictFrom(env, env.CleanCustomer("c1"))
	approve(env, testkit.Reviewer2, id, "")
	if err := env.AdminSim.SetFault(actions.TimingOut); err != nil {
		t.Fatal(err)
	}
	for attempt := int32(1); attempt <= actions.MaxAttempts; attempt++ {
		if done := env.DeliverWriteBacks(); done.Retrying+done.Failed != 1 {
			t.Fatalf("attempt %d: %+v", attempt, done)
		}
		if done := env.DeliverWriteBacks(); done != (actions.Delivered{}) {
			t.Fatalf("retried before its backoff: %+v", done)
		}
		env.Clock.Advance(actions.Backoff(attempt) + time.Second)
	}
	a := action(env, testkit.Reviewer2, id)
	if a["status"] != "approved" || a["applied"] != false || a["write_back_state"] != "failed" {
		t.Fatalf("after %d timeouts: %v", actions.MaxAttempts, a)
	}
	failed := a["write_back"].(map[string]any)["failed_case_id"].(string)
	if err := env.AdminSim.SetFault(actions.Healthy); err != nil {
		t.Fatal(err)
	}
	env.Call(testkit.OpsAdmin, http.MethodPost, "/write-back-failures/"+failed+"/claim", nil)
	response := env.Call(testkit.OpsAdmin, http.MethodPost, "/write-back-failures/"+failed+"/resolve", map[string]any{"outcome": "retry", "note": "The admin was down for maintenance."})
	if response.Status != http.StatusOK {
		t.Fatalf("retry: %d %s", response.Status, response.Body)
	}
	env.DeliverWriteBacks()
	if a := action(env, testkit.Reviewer2, id); a["status"] != "applied" {
		t.Fatalf("after retry %v", a)
	}
}

// A reply lost after the change landed: the retry carries the same idempotency key, so the
// change is applied once. And three straight retries of one key change the account once.
func TestARetriedWriteBackChangesTheAccountOnce(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	withdrawal := env.Withdraw(c, 20000)["id"].(string)
	id := proposed(env, testkit.Reviewer, withdrawal, map[string]any{"action": "add_note", "note": "Asked for proof of address.", "reason": "Address mismatch."})
	approve(env, testkit.Reviewer2, id, "")
	if err := env.AdminSim.SetFault(actions.LostReply); err != nil {
		t.Fatal(err)
	}
	if done := env.DeliverWriteBacks(); done.Retrying != 1 {
		t.Fatalf("lost reply: %+v", done)
	}
	if err := env.AdminSim.SetFault(actions.Healthy); err != nil {
		t.Fatal(err)
	}
	env.Clock.Advance(actions.Backoff(1) + time.Second)
	env.DeliverWriteBacks()
	if notes := env.Scalar(`SELECT jsonb_array_length(notes) FROM sim_admin_accounts WHERE customer_id = 'c1'`); notes != int32(1) {
		t.Fatalf("notes after a retry: %v", notes)
	}

	key := uuid.New()
	change := actions.Change{IdempotencyKey: key, CustomerID: "c1", Action: "add_flag", Flag: "qr_never"}
	for range 3 {
		if _, err := env.AdminSim.Apply(context.Background(), change); err != nil {
			t.Fatal(err)
		}
	}
	if n := env.Scalar(`SELECT count(*) FROM sim_admin_requests WHERE idempotency_key = $1`, key); n != int64(1) {
		t.Fatalf("requests for one key: %v", n)
	}
	if flags := simAccount(env, "c1").Flags; !slices.Equal(flags, []string{"qr_never"}) {
		t.Fatalf("flags %v", flags)
	}
}

// An unrestrict waits for an open document case, unless the approver writes an override note.
func TestAnUnrestrictWaitsForAnOpenDocumentCase(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	withdrawal := env.Withdraw(c, 20000)["id"].(string)
	env.Exec(`INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
		VALUES ($1, 'document_request', 'c1', 'requested', 'ops-admin', now(), now())`, uuid.New())
	id := proposed(env, testkit.Reviewer, withdrawal, map[string]any{"action": "unrestrict", "reason": "Restriction no longer needed."})
	response := approve(env, testkit.Reviewer2, id, "")
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "document_case_open") {
		t.Fatalf("unrestrict past an open document case: %d %s", response.Status, response.Body)
	}
	response = env.Call(testkit.Reviewer2, http.MethodPost, "/account-actions/"+id+"/decision", map[string]any{
		"outcome": "approve", "evidence_hash": action(env, testkit.Reviewer2, id)["evidence_hash"],
		"note": "Override: the document case is for a different account; confirmed with KYC.",
	})
	if response.Status != http.StatusOK {
		t.Fatalf("override: %d %s", response.Status, response.Body)
	}
}

// Reconcile compares the admin with what we approved, both ways, and finds each mismatch once.
func TestReconcileFindsAccountMismatchesEitherWay(t *testing.T) {
	env := testkit.New(t)
	_, restrict := restrictFrom(env, env.CleanCustomer("c1"))
	approve(env, testkit.Reviewer2, restrict, "")
	c2 := env.CleanCustomer("c2")
	unrestrict := proposed(env, testkit.Reviewer, env.Withdraw(c2, 10000)["id"].(string), map[string]any{"action": "unrestrict", "reason": "Cleared."})
	approve(env, testkit.Reviewer2, unrestrict, "")
	env.DeliverWriteBacks()
	if done := env.ReconcileAccounts(); done.Findings != 0 || done.Accounts != 2 {
		t.Fatalf("clean reconcile %+v", done)
	}
	ctx := context.Background()
	if err := env.AdminSim.Drift(ctx, "c1", "active"); err != nil { // Unrestricted behind our back.
		t.Fatal(err)
	}
	if err := env.AdminSim.Drift(ctx, "c2", "restricted"); err != nil { // Restricted behind our back.
		t.Fatal(err)
	}
	if done := env.ReconcileAccounts(); done.Findings != 2 {
		t.Fatalf("drift reconcile %+v", done)
	}
	if done := env.ReconcileAccounts(); done.Findings != 0 {
		t.Fatalf("found twice %+v", done)
	}
	findings := env.Call(testkit.OpsAdmin, http.MethodGet, "/account-findings", nil).JSON(t)["findings"].([]any)
	got := map[string]string{}
	for _, f := range findings {
		finding := f.(map[string]any)
		got[finding["customer_id"].(string)] = finding["expected"].(string) + "→" + finding["actual"].(string)
	}
	if got["c1"] != "restricted→active" || got["c2"] != "active→restricted" {
		t.Fatalf("findings %v", got)
	}
}

// pendingAfterChargeback: a customer with a queued withdrawal, then a chargeback.
func pendingAfterChargeback(env *testkit.Env) (testkit.Customer, string, string) {
	env.T.Helper()
	c := env.CleanCustomer("c1")
	withdrawal := env.Withdraw(c, 20000)["id"].(string)
	acks(env.T, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	id, ok := env.Scalar(`SELECT id::text FROM account_actions WHERE action = 'reject_withdrawals'`).(string)
	if !ok {
		env.T.Fatal("no reject_withdrawals proposal after a chargeback")
	}
	return c, withdrawal, id
}

// A chargeback with withdrawals pending proposes rejecting them, with the evidence. Nothing is
// rejected until a named reviewer approves it.
func TestAChargebackProposesRejectingPendingWithdrawals(t *testing.T) {
	env := testkit.New(t)
	_, withdrawal, id := pendingAfterChargeback(env)
	a := action(env, testkit.Reviewer, id)
	if a["status"] != "proposed" || a["named_approver_required"] != true || a["proposed_by"] != actions.Worker.ID ||
		!slices.Equal(toStrings(a["withdrawal_ids"]), []string{withdrawal}) {
		t.Fatalf("proposal %v", a)
	}
	if evidence := a["evidence"].(map[string]any); evidence["processor_kind"] != "chargeback" || len(evidence["pending_withdrawals"].([]any)) != 1 {
		t.Fatalf("evidence %v", evidence)
	}
	if status := env.Status(withdrawal); status == "rejected" {
		t.Fatal("rejected without an approver")
	}
	for _, user := range []string{testkit.OpsAdmin, testkit.Compliance} {
		if response := env.Call(user, http.MethodPost, "/account-actions/"+id+"/claim", nil); response.Status != http.StatusForbidden {
			t.Fatalf("%s may approve rejecting withdrawals: %d", user, response.Status)
		}
	}
	if response := approve(env, testkit.Reviewer, id, ""); response.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", response.Status, response.Body)
	}
	if status := env.Status(withdrawal); status != "rejected" {
		t.Fatalf("withdrawal %s", status)
	}
	if by := env.Scalar(`SELECT decided_by FROM decisions WHERE case_id = $1`, withdrawal); by != testkit.Reviewer {
		t.Fatalf("rejected by %v", by)
	}
	if a := action(env, testkit.Reviewer, id); a["status"] != "applied" {
		t.Fatalf("action %v", a)
	}
}

// The approval is refused when the evidence changed since the proposal: here, a new pending
// withdrawal the proposal doesn't cover.
func TestRejectingWithdrawalsIsRefusedOnChangedEvidence(t *testing.T) {
	env := testkit.New(t)
	c, _, id := pendingAfterChargeback(env)
	env.Withdraw(c, 5000)
	response := approve(env, testkit.Reviewer, id, "")
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "evidence_changed") {
		t.Fatalf("approved on changed evidence: %d %s", response.Status, response.Body)
	}
}

// The database refuses an action approved, applied or written back without an allowed person's
// approval, whatever the code does.
func TestTheDatabaseGuardsAccountActions(t *testing.T) {
	env := testkit.New(t)
	_, id := restrictFrom(env, env.CleanCustomer("c1"))
	refused := func(what, want, sql string, args ...any) {
		t.Helper()
		if err := env.TryExec(sql, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want %q, got %v", what, want, err)
		}
	}
	env.Exec(`UPDATE cases SET status = 'claimed', assignee_id = 'reviewer-2' WHERE id = $1`, id)
	refused("approved without a resolution", "without approval by an allowed person", `UPDATE cases SET status = 'approved' WHERE id = $1`, id)
	env.Exec(`UPDATE cases SET status = 'claimed', assignee_id = 'automated-reviewer' WHERE id = $1`, id)
	env.Exec(`INSERT INTO case_resolutions (case_id, outcome, note, resolved_by, resolved_at, opening) VALUES ($1, 'approved', 'auto', 'automated-reviewer', now(), 1)`, id)
	refused("approved by the automated reviewer", "without approval by an allowed person", `UPDATE cases SET status = 'approved' WHERE id = $1`, id)
	refused("a write-back for an unapproved action", "without an approved action", `INSERT INTO write_backs (action_id, idempotency_key, mode, state, next_attempt_at, created_at)
		VALUES ($1, gen_random_uuid(), 'api', 'pending', now(), now())`, id)
	refused("an evidence edit", "append-only", `UPDATE account_actions SET evidence = '{}' WHERE id = $1`, id)
}
