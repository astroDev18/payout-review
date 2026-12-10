package processor_test

import (
	"context"
	"testing"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/processor"
	"payoutreview/internal/store"
	"payoutreview/internal/testkit"
)

// A cascade runs once per triggering event: the same trigger again re-checks nothing, so a
// replayed or re-applied event can't re-run a customer's withdrawals twice.
func TestACascadeRunsOncePerTrigger(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"].(string)
	run := func(trigger string) int {
		var rerun int
		err := store.InTx(context.Background(), env.AppPool, func(q *db.Queries) error {
			e := processor.Env{Q: q, Now: env.Clock.Now(), Actor: lifecycle.Actor{ID: domain.ActorPaymentProvider},
				Policy:   func(context.Context) (investigation.Policy, error) { return investigation.BuiltInPolicy(), nil },
				Narrator: investigation.TemplateNarrator{}}
			var err error
			rerun, err = e.Cascade(context.Background(), "c1", trigger)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return rerun
	}
	if n := run("fact:1"); n != 1 {
		t.Fatalf("first run re-checked %d", n)
	}
	if n := run("fact:1"); n != 0 {
		t.Fatalf("the same trigger re-checked %d again", n)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'reinvestigated'`, id); n != int64(1) {
		t.Fatalf("%v re-checks on record", n)
	}
}
