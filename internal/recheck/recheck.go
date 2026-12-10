// Package recheck re-runs the checks on a customer's open withdrawals when something about the
// customer changes outside ingest: a chargeback, an alert opening or closing, a status mapped.
// Each trigger runs once: the cascades table refuses a second run of the same key, so a replayed
// event or a re-applied fact can't re-check the same withdrawals twice.
package recheck

import (
	"context"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Env is what a re-check needs: the caller's transaction, clock, actor and policy.
type Env struct {
	Q        *db.Queries
	Now      time.Time
	Actor    lifecycle.Actor
	Policy   func(context.Context) (investigation.Policy, error)
	Narrator investigation.Narrator
}

// Customer re-runs every open withdrawal of the customer, in the caller's transaction, unless
// this trigger already ran. It returns how many it re-checked (0 when the trigger had run).
func Customer(ctx context.Context, e Env, customerID, trigger string) (int, error) {
	if err := e.Q.LockOpenWithdrawalsForCustomer(ctx, &customerID); err != nil {
		return 0, err
	}
	open, err := e.Q.OpenWithdrawalsForCustomer(ctx, customerID)
	if err != nil {
		return 0, err
	}
	claimed, err := store.Optional(e.Q.InsertCascade(ctx, db.InsertCascadeParams{
		TriggerKey: trigger, CustomerID: customerID, Rerun: int32(len(open)), RanAt: e.Now,
	}))
	if err != nil || claimed == nil {
		return 0, err
	}
	if len(open) == 0 {
		return 0, nil
	}
	policy, err := e.Policy(ctx)
	if err != nil {
		return 0, err
	}
	for _, w := range open {
		recommendation, err := investigation.Record(ctx, e.Q, w, policy, e.Narrator)
		if err != nil {
			return 0, err
		}
		err = lifecycle.Record(ctx, e.Q, w.ID, e.Actor, domain.ActionReinvestigated, map[string]any{
			"trigger": trigger, "recommendation_id": recommendation.ID, "outcome": recommendation.Outcome,
			"policy_version": recommendation.PolicyVersion,
		})
		if err != nil {
			return 0, err
		}
	}
	return len(open), nil
}
