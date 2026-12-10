package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
	"payoutreview/internal/reconcile"
	"payoutreview/internal/store"
	"payoutreview/internal/testkit"
)

func event(id any, status string) map[string]any {
	return map[string]any{
		"event_id": "evt-" + uuid.NewString()[:8], "withdrawal_id": id, "status": status,
		"occurred_at": testkit.Now.Format(time.RFC3339),
	}
}

func outcome(t *testing.T, response testkit.Response) string {
	t.Helper()
	if response.Status != http.StatusOK {
		t.Fatalf("callback: %d %s", response.Status, response.Body)
	}
	return response.JSON(t)["outcome"].(string)
}

func TestPaidOnlyWhenTheProviderConfirms(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	if status := env.Status(id); status != "approved" {
		t.Fatalf("approval alone must not mark paid, got %s", status)
	}
	outcome(t, env.ProviderCallback(event(id, "received")))
	if status := env.Status(id); status != "submitted" {
		t.Fatalf("provider received it: status %s, want submitted", status)
	}
	outcome(t, env.ProviderCallback(event(id, "paid")))
	if status := env.Status(id); status != "paid" {
		t.Fatalf("provider confirmed: status %s, want paid", status)
	}
}

func TestARetriedCallbackNeverAppliesTwice(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	paid := event(id, "paid")

	first := env.ProviderCallback(paid)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if retry := env.ProviderCallback(paid); retry.JSON(t)["duplicate"] != true {
				t.Errorf("retry not reported as a duplicate: %s", retry.Body)
			}
		})
	}
	wg.Wait()
	if outcome(t, first) != "applied" {
		t.Fatalf("first: %s", first.Body)
	}
	if count := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'provider_confirmed_paid'`, id); count != int64(
		1,
	) {
		t.Fatalf("%v paid events, want 1", count)
	}

	reused := event(id, "failed")
	reused["event_id"] = paid["event_id"]
	if response := env.ProviderCallback(reused); !slices.Contains(response.ErrorCodes(t), "event_id_reused") {
		t.Fatalf("same event_id, different body: %d %s", response.Status, response.Body)
	}
}

func TestUnknownOrIllegalProviderReportsAreRecordedButNeverApplied(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	approved := env.Approved(c, 10000)
	rejected := env.Withdraw(c, 10000)["id"]
	env.Claim(testkit.Reviewer, rejected)
	env.Decide(testkit.Reviewer, rejected, "reject", "Customer cancelled")

	tests := []struct {
		name     string
		event    map[string]any
		want     string
		statusOf any
		status   string
	}{
		{"unknown status", event(approved, "settled_maybe"), "refused_unknown_status", approved, "approved"},
		{
			"paid on a rejected withdrawal",
			event(rejected, "paid"),
			"refused_illegal_transition",
			rejected,
			"rejected",
		},
		{"withdrawal we never made", event(uuid.NewString(), "paid"), "refused_unknown_withdrawal", nil, ""},
		{"not even a UUID", event("their-own-id", "paid"), "refused_unknown_withdrawal", nil, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := outcome(t, env.ProviderCallback(test.event)); got != test.want {
				t.Fatalf("outcome %s, want %s", got, test.want)
			}
			if test.statusOf != nil && env.Status(test.statusOf) != test.status {
				t.Fatalf("status changed to %s", env.Status(test.statusOf))
			}
		})
	}
	refused := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/reconciliation", nil).JSON(t)["refused_provider_events"].([]any)
	if len(refused) != len(tests) {
		t.Fatalf("ops sees %d refused events, want %d", len(refused), len(tests))
	}
}

func TestARetriedRefusedCallbackIsRecordedOnce(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	unknown := event(id, "settled_maybe")
	for range 3 {
		env.ProviderCallback(unknown)
	}
	if count := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'provider_event_refused'`, id); count != int64(
		1,
	) {
		t.Fatalf("%v refusal events for one event_id, want 1", count)
	}
}

func TestAnUnsignedCallbackIsRefused(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	response := env.SignedCallback(
		[]byte(
			`{"event_id":"e1","withdrawal_id":"`+id+`","status":"paid","occurred_at":"2026-11-25T15:00:00Z"}`,
		),
		"forged",
	)
	if response.Status != http.StatusUnauthorized || env.Status(id) != "approved" {
		t.Fatalf("forged callback: %d, status %s", response.Status, env.Status(id))
	}
}

func runReconcile(t *testing.T, env *testkit.Env) int {
	t.Helper()
	var found int
	err := store.InTx(context.Background(), env.Pool, func(q *db.Queries) error {
		var err error
		found, err = reconcile.Run(
			context.Background(),
			q,
			env.Clock.Now(),
			investigation.BuiltInPolicy(),
			uuid.New(),
		)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestApprovedButNeverReceivedSurfacesOnItsOwn(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	stuck := env.Approved(c, 10000)
	acknowledged := env.Approved(c, 10000)
	env.ProviderCallback(event(acknowledged, "received"))

	if found := runReconcile(t, env); found != 0 {
		t.Fatalf("flagged %d before any timeout passed", found)
	}
	env.Clock.Advance(31 * time.Minute)
	if found := runReconcile(t, env); found != 1 {
		t.Fatalf("flagged %d, want only the unacknowledged one", found)
	}
	if found := runReconcile(t, env); found != 0 {
		t.Fatalf("re-running flagged %d again; it must be idempotent", found)
	}

	findings := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/reconciliation", nil).JSON(t)["open_findings"].([]any)
	if len(findings) != 1 || findings[0].(map[string]any)["withdrawal_id"] != stuck {
		t.Fatalf("open findings = %v", findings)
	}
	issues := env.Call(testkit.Support, http.MethodGet, "/support/withdrawals/"+stuck, nil).JSON(t)["payment_issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("support should see the payment issue, got %v", issues)
	}

	// The provider finally reports it: the finding closes without being edited.
	env.ProviderCallback(event(stuck, "received"))
	if findings := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/reconciliation", nil).JSON(t)["open_findings"].([]any); len(
		findings,
	) != 0 {
		t.Fatalf("finding still open after the provider caught up: %v", findings)
	}
}
