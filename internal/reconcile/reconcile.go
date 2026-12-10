// Package reconcile finds payouts the provider has gone quiet on, so they surface on their own
// instead of waiting for a customer to complain. Run it on a schedule: `reconcile`.
package reconcile

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

type rule struct {
	status  domain.WithdrawalStatus
	kind    domain.FindingKind
	timeout func(investigation.Policy) time.Duration
	message string
}

var rules = []rule{
	{
		status:  domain.StatusApproved,
		kind:    domain.FindingApprovedNotAcknowledged,
		timeout: func(p investigation.Policy) time.Duration { return p.ProviderAckTimeout },
		message: "Approved here %s ago; the provider has not acknowledged receiving it.",
	},
	{
		status:  domain.StatusSubmitted,
		kind:    domain.FindingSubmittedNotConfirmed,
		timeout: func(p investigation.Policy) time.Duration { return p.ProviderConfirmTimeout },
		message: "The provider acknowledged it %s ago but has not confirmed payment or failure.",
	},
}

// Run records one finding per stuck withdrawal and kind. Re-running is safe: a finding that
// already exists is not written or audited again.
func Run(
	ctx context.Context,
	q *db.Queries,
	now time.Time,
	policy investigation.Policy,
	traceID uuid.UUID,
) (int, error) {
	actor := lifecycle.Actor{ID: domain.ActorReconciler, TraceID: traceID}
	found := 0
	for _, r := range rules {
		stuck, err := q.WithdrawalsInStatusSince(ctx, db.WithdrawalsInStatusSinceParams{
			Status: r.status, StatusChangedAt: now.Add(-r.timeout(policy)),
		})
		if err != nil {
			return found, fmt.Errorf("find %s withdrawals: %w", r.status, err)
		}
		for _, w := range stuck {
			message := fmt.Sprintf(r.message, elapsed(now.Sub(w.StatusChangedAt)))
			finding, err := store.Optional(q.InsertFinding(ctx, db.InsertFindingParams{
				WithdrawalID: w.ID, Kind: r.kind, StatusAtDetection: w.Status, Message: message, DetectedAt: now,
			}))
			if err != nil {
				return found, fmt.Errorf("record finding for %s: %w", w.ID, err)
			}
			if finding == nil {
				continue // Already flagged on an earlier run.
			}
			found++
			err = lifecycle.Record(ctx, q, w.ID, actor, domain.ActionMismatchFlagged,
				map[string]any{"kind": r.kind, "message": message})
			if err != nil {
				return found, err
			}
		}
	}
	return found, nil
}

// elapsed reads as a person would say it: "45 minutes", "26 hours".
func elapsed(span time.Duration) string {
	if span < 2*time.Hour {
		return fmt.Sprintf("%d minutes", int(span.Minutes()))
	}
	return fmt.Sprintf("%d hours", int(span.Hours()))
}
