package processor

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
)

const (
	// OutageMinimum is how many payouts must go quiet on one processor, with nothing heard from
	// it since the first of them, before they are one outage instead of separate cases.
	OutageMinimum = 5
	// DepositSettleWindow is how long a deposit may sit pending at its processor.
	DepositSettleWindow = 5 * 24 * time.Hour
)

// Watched is what one reliability pass opened.
type Watched struct {
	MissingEvents int `json:"missing_events"`
	Outages       int `json:"outages"`
	Linked        int `json:"linked_to_outages"`
}

// Watch opens a missing-event case for each payment with no final status past its window, and
// one outage case per processor that went quiet on many at once. Re-running is safe: an open
// case for the same payment or processor is found, not duplicated. Run it with reconcile.
func (e Env) Watch(ctx context.Context, policy investigation.Policy) (Watched, error) {
	var watched Watched
	stuck, err := e.Q.StuckPayouts(ctx, db.StuckPayoutsParams{
		ApprovedBefore:  e.Now.Add(-policy.ProviderAckTimeout),
		SubmittedBefore: e.Now.Add(-policy.ProviderConfirmTimeout),
	})
	if err != nil {
		return watched, err
	}
	byAdapter := map[string][]db.WithdrawalCase{}
	var order []string
	for _, w := range stuck {
		if _, ok := byAdapter[w.Processor]; !ok {
			order = append(order, w.Processor)
		}
		byAdapter[w.Processor] = append(byAdapter[w.Processor], w)
	}
	for _, adapter := range order {
		payouts := byAdapter[adapter]
		outage, err := e.outage(ctx, adapter, payouts)
		if err != nil {
			return watched, err
		}
		if outage != nil {
			watched.Outages++
			for _, w := range payouts {
				if err := e.link(ctx, *outage, w.ID, "silenced_by_outage"); err != nil {
					return watched, err
				}
				watched.Linked++
			}
			continue
		}
		for _, w := range payouts {
			withdrawalID := w.ID
			_, created, err := e.openCase(ctx, newCase{
				adapter: adapter, kind: "missing_event", itemRef: fmt.Sprintf("payout:%s:%s", w.ID, w.Status),
				customerID: &w.CustomerID, withdrawalID: &withdrawalID, amount: &w.AmountCents,
				details: map[string]any{
					"waiting_for": "a final status (paid or failed)", "status": w.Status, "since": w.StatusChangedAt,
				},
			})
			if err != nil {
				return watched, err
			}
			if created {
				watched.MissingEvents++
			}
		}
	}

	deposits, err := e.Q.StuckDeposits(ctx, e.Now.Add(-DepositSettleWindow))
	if err != nil {
		return watched, err
	}
	for _, fact := range deposits {
		_, created, err := e.openCase(ctx, newCase{
			adapter: fact.Adapter, kind: "missing_event", itemRef: fmt.Sprintf("deposit:%s:pending", *fact.DepositID),
			customerID: fact.CustomerID, depositID: fact.DepositID, amount: fact.AmountCents,
			details: map[string]any{"waiting_for": "settled, declined or returned", "pending_since": fact.OccurredAt},
		})
		if err != nil {
			return watched, err
		}
		if created {
			watched.MissingEvents++
		}
	}
	return watched, nil
}

// outage returns the open outage case for an adapter when its stuck payouts look like one: many
// at once, and nothing heard from the processor since the first of them went out.
func (e Env) outage(ctx context.Context, adapter string, payouts []db.WithdrawalCase) (*uuid.UUID, error) {
	open, err := e.Q.OpenProcessorCasesOfKind(ctx, db.OpenProcessorCasesOfKindParams{Adapter: adapter, Kind: "outage"})
	if err != nil {
		return nil, err
	}
	if len(open) > 0 {
		return &open[0].ProcessorCase.ID, nil
	}
	if len(payouts) < OutageMinimum {
		return nil, nil
	}
	first := payouts[0].StatusChangedAt
	heard, err := e.Q.LastHeardFrom(ctx, adapter)
	if err != nil {
		return nil, err
	}
	if heard.After(first) {
		return nil, nil // The processor is answering; these are separate gaps.
	}
	c, _, err := e.openCase(ctx, newCase{
		adapter: adapter, kind: "outage", itemRef: adapter + "|" + first.UTC().Format(time.RFC3339),
		details: map[string]any{
			"payouts": len(payouts), "quiet_since": first, "last_heard": heard,
			"why": fmt.Sprintf("%d payouts have had no status from %s, and nothing has arrived from it since the first.", len(payouts), adapter),
		},
	})
	if err != nil {
		return nil, err
	}
	return &c.ID, nil
}
