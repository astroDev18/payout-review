package httpapi_test

import (
	"strings"
	"testing"

	"payoutreview/internal/testkit"
)

// The database refuses invalid states even if a future code path forgets a rule. Each test
// bypasses the API and attacks the tables directly.

func mustRefuse(t *testing.T, err error, fragment string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the database accepted it; want an error containing %q", fragment)
	}
	if !strings.Contains(err.Error(), fragment) {
		t.Fatalf("error %q does not contain %q", err, fragment)
	}
}

func TestApprovalWithoutAReviewersDecisionIsImpossible(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Exec(`UPDATE cases SET status = 'claimed', assignee_id = 'reviewer-1' WHERE id = $1`, id)
	mustRefuse(t, env.TryExec(`UPDATE cases SET status = 'approved' WHERE id = $1`, id),
		"without a reviewer's decision")
}

func TestOnlyTheAssignedReviewerCanRecordADecision(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	recommendation := env.RecommendationID(id)
	for _, decider := range []string{testkit.Reviewer2, testkit.OpsAdmin, "automated-reviewer"} {
		mustRefuse(
			t,
			env.TryExec(
				`INSERT INTO decisions (case_id, outcome, recommendation_id, overrode, decided_by, decided_at)
			VALUES ($1, 'approve', $2, false, $3, now())`,
				id,
				recommendation,
				decider,
			),
			"only the assigned reviewer",
		)
	}
}

func TestADecisionMustCiteItsOwnRecommendation(t *testing.T) {
	env := testkit.New(t)
	first := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	second := env.Withdraw(env.CleanCustomer("c2"), 20000)["id"]
	env.Claim(testkit.Reviewer, first)
	mustRefuse(
		t,
		env.TryExec(
			`INSERT INTO decisions (case_id, outcome, recommendation_id, overrode, decided_by, decided_at)
		VALUES ($1, 'approve', $2, false, 'reviewer-1', now())`,
			first,
			env.RecommendationID(second),
		),
		"cite a recommendation for its own withdrawal",
	)
}

func TestARejectionOrOverrideMustSayWhy(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	for _, values := range []string{"'reject', false, NULL", "'approve', true, '  '"} {
		mustRefuse(
			t,
			env.TryExec(
				`INSERT INTO decisions (case_id, outcome, overrode, note, recommendation_id, decided_by, decided_at)
			VALUES ($1, `+values+`, $2, 'reviewer-1', now())`,
				id,
				env.RecommendationID(id),
			),
			"decision_explained",
		)
	}
}

func TestDecisionsAndHistoryCannotBeRewritten(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	attacks := []string{
		`UPDATE decisions SET outcome = 'reject', note = 'changed my mind' WHERE case_id = $1`,
		`DELETE FROM decisions WHERE case_id = $1`,
		`UPDATE audit_events SET actor_id = 'ops-admin' WHERE case_id = $1`,
		`DELETE FROM audit_events WHERE case_id = $1`,
		`UPDATE recommendations SET outcome = 'approve' WHERE case_id = $1`,
		`DELETE FROM recommendations WHERE case_id = $1`,
	}
	for _, attack := range attacks {
		mustRefuse(t, env.TryExec(attack, id), "append-only")
	}
	for _, table := range []string{"decisions", "audit_events", "recommendations", "provider_events", "reconciliation_findings", "withdrawals"} {
		mustRefuse(t, env.TryExec(`TRUNCATE `+table+` CASCADE`), "append-only")
	}
}

func TestNoNewEvidenceAfterADecision(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	mustRefuse(
		t,
		env.TryExec(
			`INSERT INTO recommendations (case_id, outcome, policy_version, checks, sar_reasons, created_by)
		VALUES ($1, 'reject', 'x', '[]', '{}', 'automated-reviewer')`,
			id,
		),
		"evidence is final",
	)
}

func TestTheStateMachineIsEnforcedByTheDatabase(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	queued := env.Withdraw(c, 10000)["id"]
	approved := env.Approved(c, 10000)
	env.Exec(
		`INSERT INTO payment_methods (id, customer_id, kind, holder_name, holder_type, fingerprint, ownership_verified, created_at)
		VALUES ('c1-card-2', 'c1', 'card', 'Ada Lovelace', 'individual', 'fp-2', true, now())`,
	)
	tests := []struct {
		name, sql string
		id        any
		message   string
	}{
		{
			"skip review",
			`UPDATE cases SET status = 'approved', assignee_id = 'reviewer-1' WHERE id = $1`,
			queued,
			"cannot move from queued to approved",
		},
		{
			"send an approved one back to the queue",
			`UPDATE cases SET status = 'queued', assignee_id = NULL WHERE id = $1`,
			approved,
			"cannot move from approved to queued",
		},
		{
			"change the amount",
			`UPDATE withdrawals SET amount_cents = amount_cents + 1 WHERE id = $1`,
			queued,
			"request details",
		},
		{
			"redirect the payout",
			`UPDATE withdrawals SET payout_method_id = 'c1-card-2' WHERE id = $1`,
			queued,
			"request details",
		},
		{
			"swap the approver",
			`UPDATE cases SET assignee_id = 'reviewer-2' WHERE id = $1`,
			approved,
			"cannot move from approved to approved",
		},
		{"delete", `DELETE FROM withdrawals WHERE id = $1`, queued, "cannot be deleted"},
		{"delete the case", `DELETE FROM cases WHERE id = $1`, queued, "cannot be deleted"},
		{"retype the case", `UPDATE cases SET case_type = 'alert', status = 'open', assignee_id = NULL WHERE id = $1`, queued, "cannot change"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mustRefuse(t, env.TryExec(test.sql, test.id), test.message)
		})
	}
	mustRefuse(
		t,
		env.TryExec(
			`INSERT INTO cases (id, case_type, customer_id, status, assignee_id, created_by, opened_at, status_changed_at)
		VALUES (gen_random_uuid(), 'withdrawal', 'c1', 'approved', 'reviewer-1', 'platform-wallet', now(), now())`,
		),
		"must start received",
	)
}

func TestPaidAndRejectedAreFinal(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	rejected := env.Withdraw(c, 10000)["id"]
	env.Claim(testkit.Reviewer, rejected)
	env.Decide(testkit.Reviewer, rejected, "reject", "Customer asked to cancel")
	mustRefuse(
		t,
		env.TryExec(`UPDATE cases SET status = 'approved' WHERE id = $1`, rejected),
		"is rejected and final",
	)
}

func TestMoneyIsPositiveWholeCentsInUSD(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	// A case and its withdrawal in one statement, so only the money columns can make it fail.
	insert := func(values string) error {
		return env.TryExec(`WITH c AS (
			INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
			VALUES (gen_random_uuid(), 'withdrawal', 'c1', 'received', 'platform-wallet', now(), now()) RETURNING id)
		INSERT INTO withdrawals (id, external_reference, customer_id, payout_method_id, amount_cents, currency, created_by, requested_at, customer_requested_at)
		SELECT id, gen_random_uuid()::text, 'c1', 'c1-card', ` + values + `, 'platform-wallet', now(), now() FROM c`)
	}
	if err := insert("100, 'USD'"); err != nil {
		t.Fatalf("a valid withdrawal was refused, so this test proves nothing: %v", err)
	}
	for _, values := range []string{"0, 'USD'", "-100, 'USD'", "100, 'EUR'"} {
		if insert(values) == nil {
			t.Errorf("accepted %s", values)
		}
	}
}

// The API's own login can't rewrite history even with the triggers gone: the grants refuse it
// first. This is the second wall behind the append-only triggers.
func TestTheAppLoginCannotEditOrDeleteHistory(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	attacks := []string{
		`UPDATE decisions SET outcome = 'reject' WHERE case_id = $1`,
		`DELETE FROM decisions WHERE case_id = $1`,
		`UPDATE audit_events SET actor_id = 'ops-admin' WHERE case_id = $1`,
		`DELETE FROM audit_events WHERE case_id = $1`,
		`UPDATE recommendations SET outcome = 'approve' WHERE case_id = $1`,
		`UPDATE withdrawals SET amount_cents = 1 WHERE id = $1`,
		`DELETE FROM cases WHERE id = $1`,
		`UPDATE case_transitions SET to_status = 'approved' WHERE $1::uuid IS NOT NULL`,
	}
	for _, attack := range attacks {
		mustRefuse(t, env.TryExecAsApp(attack, id), "permission denied")
	}
	for _, table := range []string{"decisions", "audit_events", "withdrawals", "cases", "ledger_entries"} {
		mustRefuse(t, env.TryExecAsApp(`TRUNCATE `+table+` CASCADE`), "permission denied")
	}
	// An admin may change a role, but never silently: the database wants the record first.
	mustRefuse(t, env.TryExecAsApp(`UPDATE users SET role = 'ops_admin' WHERE id = 'reviewer-1' AND $1::uuid IS NOT NULL`, id), "role_changed event")
}
