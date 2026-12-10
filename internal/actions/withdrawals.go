package actions

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/mutation"
	"payoutreview/internal/store"
)

// pendingEvidence is what a reject-withdrawals proposal rests on: the dispute and which of the
// customer's withdrawals are still pending, with their amounts. Statuses that don't change
// that (queued to claimed) are left out, so only a real change refuses the approval.
func pendingEvidence(ctx context.Context, q *db.Queries, disputeID uuid.UUID, customerID string) (map[string]any, []uuid.UUID, error) {
	dispute, err := q.GetProcessorCase(ctx, disputeID)
	if err != nil {
		return nil, nil, err
	}
	disputeCase, err := q.GetCase(ctx, disputeID)
	if err != nil {
		return nil, nil, err
	}
	open, err := q.OpenWithdrawalsForCustomer(ctx, customerID)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]uuid.UUID, 0, len(open))
	withdrawals := make([]map[string]any, 0, len(open))
	for _, w := range open {
		ids = append(ids, w.ID)
		withdrawals = append(withdrawals, map[string]any{
			"id": w.ID, "reference": w.ExternalReference, "amount_cents": w.AmountCents,
		})
	}
	return map[string]any{
		"case_id": disputeID, "case_type": "processor", "customer_id": customerID,
		"processor": dispute.Adapter, "processor_kind": dispute.Kind, "item_ref": dispute.ItemRef,
		"deposit_id": dispute.DepositID, "amount_cents": dispute.AmountCents,
		"processor_reason_code": dispute.ProcessorReasonCode,
		"dispute_open":          disputeCase.Status == "declined" || disputeCase.Status == "under_review",
		"pending_withdrawals":   withdrawals,
	}, ids, nil
}

// ProposeRejectPending proposes rejecting a customer's pending withdrawals after a decline or
// chargeback, with the dispute and the withdrawals as evidence. It only proposes: a named
// reviewer approves, and the approval is refused if the evidence changed since.
func (e Env) ProposeRejectPending(ctx context.Context, disputeID uuid.UUID, customerID string) (*uuid.UUID, error) {
	if err := e.Q.LockKey(ctx, "account-actions|"+customerID); err != nil {
		return nil, err
	}
	evidence, ids, err := pendingEvidence(ctx, e.Q, disputeID, customerID)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	open, err := e.Q.OpenActionsForCustomer(ctx, customerID)
	if err != nil {
		return nil, err
	}
	for _, o := range open {
		if o.AccountAction.Action == "reject_withdrawals" && o.AccountAction.ProposedFrom != nil && *o.AccountAction.ProposedFrom == disputeID {
			return &o.AccountAction.ID, nil // Already proposed for this dispute.
		}
	}
	kind, _ := evidence["processor_kind"].(string)
	id, err := e.insert(ctx, insertion{
		action: "reject_withdrawals", category: "withdrawals", customerID: customerID, from: &disputeID,
		reason:   fmt.Sprintf("A %s on this customer's deposit; %d withdrawal(s) still pending.", kind, len(ids)),
		evidence: evidence, withdrawals: ids,
	})
	if err == nil && mutation.On("reject_without_approver") { // Eval break: execute it unapproved.
		a, getErr := e.Q.GetAccountAction(ctx, id)
		if getErr != nil {
			return nil, getErr
		}
		if _, err := e.rejectWithdrawals(ctx, a.AccountAction, a.Case, "executed without approval"); err != nil {
			return nil, err
		}
	}
	return &id, err
}

// rejectWithdrawals carries out an approved reject-withdrawals action: each withdrawal still
// pending gets the approving reviewer's own rejection decision, so the database's rule that a
// rejection is a reviewer's decision holds. Withdrawals another reviewer is working are left to
// them, and listed.
func (e Env) rejectWithdrawals(ctx context.Context, a db.AccountAction, c db.Case, note string) (Decided, error) {
	if a.ProposedFrom == nil {
		return Decided{}, fmt.Errorf("reject_withdrawals action %s has no dispute", a.ID)
	}
	if err := e.Q.LockKey(ctx, "account-actions|"+a.CustomerID); err != nil {
		return Decided{}, err
	}
	if err := e.Q.LockOpenWithdrawalsForCustomer(ctx, &a.CustomerID); err != nil {
		return Decided{}, err
	}
	current, _, err := pendingEvidence(ctx, e.Q, *a.ProposedFrom, a.CustomerID)
	if err != nil {
		return Decided{}, err
	}
	if _, hash := hashed(current); hash != a.EvidenceHash {
		return Decided{}, stale("The dispute or the pending withdrawals changed since this was proposed. Reject this proposal; a new one reflects the change.")
	}
	if note == "" {
		note = "Approved as proposed."
	}
	decided, err := e.close(ctx, a, c, "approved", note, domain.ActionActionApproved)
	if err != nil {
		return Decided{}, err
	}
	why := fmt.Sprintf("Rejected under account action %s: %s", a.ID.String()[:8], a.Reason)
	for _, id := range a.WithdrawalIds {
		w, err := e.Q.GetWithdrawal(ctx, id)
		if err != nil {
			return Decided{}, err
		}
		rejected, err := e.rejectOne(ctx, w, why)
		if err != nil {
			return Decided{}, err
		}
		if rejected {
			decided.Rejected = append(decided.Rejected, w.ExternalReference)
		} else {
			decided.LeftAlone = append(decided.LeftAlone, w.ExternalReference)
		}
	}
	// Carried out here, in our own system: nothing to write back to the operator's admin.
	if err := lifecycle.MoveCase(ctx, e.Q, &decided.Case, "applied", decided.Case.AssigneeID, domain.ActionWriteBackApplied,
		map[string]any{"rejected": decided.Rejected, "left": decided.LeftAlone}, e.Actor, e.Now); err != nil {
		return Decided{}, err
	}
	decided.Outcome, decided.WriteBack = "applied", "done"
	return decided, nil
}

func (e Env) rejectOne(ctx context.Context, w db.WithdrawalCase, why string) (bool, error) {
	mine := w.ReviewerID != nil && *w.ReviewerID == e.Actor.ID
	switch {
	case w.Status == domain.StatusQueued:
		if err := lifecycle.Move(ctx, e.Q, &w, lifecycle.Change{To: domain.StatusClaimed, ReviewerID: &e.Actor.ID, Action: domain.ActionClaimed}, e.Actor, e.Now); err != nil {
			return false, err
		}
	case w.Status == domain.StatusOnHold && mine:
		if err := lifecycle.Move(ctx, e.Q, &w, lifecycle.Change{To: domain.StatusClaimed, ReviewerID: w.ReviewerID, Action: domain.ActionReleased}, e.Actor, e.Now); err != nil {
			return false, err
		}
	case w.Status == domain.StatusClaimed && mine:
	default:
		return false, nil // Received (still being checked), decided, or with another reviewer.
	}
	rec, err := store.Optional(e.Q.LatestRecommendation(ctx, w.ID))
	if err != nil || rec == nil {
		return false, err
	}
	decision, err := e.Q.InsertDecision(ctx, db.InsertDecisionParams{
		CaseID: w.ID, Outcome: domain.DecideReject, RecommendationID: rec.ID,
		Overrode: string(rec.Outcome) != string(domain.DecideReject), Note: &why,
		DecidedBy: &e.Actor.ID, DecidedAt: e.Now,
	})
	if err != nil {
		return false, err
	}
	err = lifecycle.Move(ctx, e.Q, &w, lifecycle.Change{
		To: domain.StatusRejected, ReviewerID: w.ReviewerID, Action: domain.ActionRejected,
		Details: map[string]any{"decision_id": decision.ID, "recommendation_id": rec.ID, "account_action": true},
	}, e.Actor, e.Now)
	return err == nil, err
}
