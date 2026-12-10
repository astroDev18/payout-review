package processor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/mutation"
	"payoutreview/internal/recheck"
	"payoutreview/internal/store"
)

// caseTypes is the case type each processor case kind is worked as.
var caseTypes = map[string]string{
	"chargeback":                "chargeback",
	"decline":                   "decline",
	"unmatched":                 "processor_unmatched",
	"status_unknown":            "processor_status_unknown",
	"missing_event":             "processor_issue",
	"outage":                    "processor_issue",
	"discrepancy":               "processor_issue",
	"tracker_only":              "processor_issue",
	"charged_back_after_payout": "processor_issue",
	"unreadable_row":            "processor_issue",
}

// CaseTypes lists the case types processors open, for the queue and the UI.
var CaseTypes = []string{"chargeback", "decline", "processor_unmatched", "processor_status_unknown", "processor_issue"}

var initialStatus = map[string]string{
	"chargeback": "declined", "decline": "declined",
	"processor_unmatched": "open", "processor_status_unknown": "open", "processor_issue": "open",
}

type newCase struct {
	adapter, kind, itemRef string
	customerID, depositID  *string
	withdrawalID           *uuid.UUID
	amount, depositAmount  *int64
	reason, rawStatus      *string
	matchedBy              *string
	urgent                 bool
	details                map[string]any
	event                  *int64
}

// openCase opens the case for one thing, or finds it: the same dispute, word or withdrawal seen
// again is the same case, never a second one.
func (e Env) openCase(ctx context.Context, n newCase) (db.ProcessorCase, bool, error) {
	if err := e.Q.LockKey(ctx, "case|"+n.adapter+"|"+n.kind+"|"+n.itemRef); err != nil {
		return db.ProcessorCase{}, false, err
	}
	existing, err := store.Optional(e.Q.FindProcessorCase(ctx, db.FindProcessorCaseParams{
		Adapter: n.adapter, Kind: n.kind, ItemRef: n.itemRef,
	}))
	if err != nil || existing != nil {
		if existing != nil {
			return *existing, false, nil
		}
		return db.ProcessorCase{}, false, err
	}
	caseType := caseTypes[n.kind]
	id := uuid.New()
	err = e.Q.InsertCase(ctx, db.InsertCaseParams{
		ID: id, CaseType: caseType, CustomerID: n.customerID, Status: initialStatus[caseType],
		CreatedBy: e.Actor.ID, OpenedAt: e.Now,
	})
	if err != nil {
		return db.ProcessorCase{}, false, fmt.Errorf("open %s case: %w", n.kind, err)
	}
	details, err := json.Marshal(n.details)
	if err != nil {
		return db.ProcessorCase{}, false, err
	}
	matchedBy := n.matchedBy
	if matchedBy != nil && *matchedBy == "" {
		matchedBy = nil
	}
	c, err := e.Q.InsertProcessorCase(ctx, db.InsertProcessorCaseParams{
		ID: id, Adapter: n.adapter, Kind: n.kind, ItemRef: n.itemRef, DepositID: n.depositID,
		WithdrawalID: n.withdrawalID, AmountCents: n.amount, DepositAmountCents: n.depositAmount,
		ProcessorReasonCode: n.reason, RawStatus: n.rawStatus, MatchedBy: matchedBy, Urgent: n.urgent,
		Details: details, OpenedByEvent: n.event,
	})
	if err != nil {
		return db.ProcessorCase{}, false, fmt.Errorf("record %s case: %w", n.kind, err)
	}
	err = lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionOpened, map[string]any{
		"kind": n.kind, "adapter": n.adapter, "item_ref": n.itemRef, "urgent": n.urgent, "fact_id": n.event,
	})
	return c, true, err
}

// statusCase is the one grouped case for a word an adapter's map doesn't have. Every fact and
// withdrawal it blocks points at it, so it is investigated once, not by every reviewer.
func (e Env) statusCase(ctx context.Context, adapter, word string, kind Kind) (db.ProcessorCase, error) {
	c, created, err := e.openCase(ctx, newCase{
		adapter: adapter, kind: "status_unknown", itemRef: statusCaseRef(word), rawStatus: &word,
		details: map[string]any{"first_kind": kind},
	})
	if err != nil {
		return c, err
	}
	if !created {
		err = lifecycle.Record(ctx, e.Q, c.ID, e.Actor, domain.ActionProcessorEvent,
			map[string]any{"status": word, "kind": kind})
	}
	return c, err
}

// unmatchedCase is a row that matched no deposit: a person finds it. Near matches (same amount,
// same day) are listed for them, never picked.
func (e Env) unmatchedCase(ctx context.Context, adapter string, item Item, fact db.ProcessorEvent) (db.ProcessorCase, error) {
	var candidates []map[string]any
	if item.AmountCents > 0 {
		day := item.OccurredAt
		if item.TransactionDate != nil {
			day = *item.TransactionDate
		}
		start := day.UTC().Truncate(24 * 3600 * 1e9)
		rows, err := e.Q.DepositCandidates(ctx, db.DepositCandidatesParams{
			AmountCents: item.AmountCents, DayStart: start.AddDate(0, 0, -1), DayEnd: start.AddDate(0, 0, 2),
		})
		if err != nil {
			return db.ProcessorCase{}, err
		}
		for _, d := range rows {
			candidates = append(candidates, map[string]any{
				"deposit_id": d.ID, "customer_id": d.CustomerID, "amount_cents": d.AmountCents,
				"created_at": d.CreatedAt, "confidence": "same amount, within a day",
			})
		}
	}
	amount := optionalCents(item.AmountCents)
	c, created, err := e.openCase(ctx, newCase{
		adapter: adapter, kind: "unmatched", itemRef: item.ItemRef, amount: amount,
		reason: optional(item.ReasonCode), rawStatus: &item.Status, event: &fact.ID,
		details: map[string]any{
			"item": item, "candidates": candidates,
			"why": "No deposit has this processor transaction ID or reference.",
		},
	})
	if err == nil && !created {
		err = lifecycle.Record(ctx, e.Q, c.ID, e.Actor, domain.ActionProcessorEvent,
			map[string]any{"status": item.Status, "fact_id": fact.ID})
	}
	return c, err
}

func (e Env) link(ctx context.Context, caseID, linked uuid.UUID, reason string) error {
	return e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: caseID, LinkedCaseID: linked, Reason: reason})
}

// closeMissing closes the missing-event cases the arriving event answers. Both the case and the
// event's own record say so.
func (e Env) closeMissing(ctx context.Context, prefix, why string) error {
	open, err := e.Q.OpenMissingEventCases(ctx, prefix)
	if err != nil {
		return err
	}
	for _, row := range open {
		if err := e.autoResolve(ctx, row.ProcessorCase.ID, why); err != nil {
			return err
		}
	}
	return nil
}

// heardFrom closes an adapter's open outage case: it is sending again.
func (e Env) heardFrom(ctx context.Context, adapter string) error {
	open, err := e.Q.OpenProcessorCasesOfKind(ctx, db.OpenProcessorCasesOfKindParams{Adapter: adapter, Kind: "outage"})
	if err != nil {
		return err
	}
	for _, row := range open {
		if err := e.autoResolve(ctx, row.ProcessorCase.ID, "The processor is sending events again."); err != nil {
			return err
		}
	}
	return nil
}

func (e Env) autoResolve(ctx context.Context, id uuid.UUID, why string) error {
	c, err := e.Q.GetCaseForUpdate(ctx, id)
	if err != nil {
		return err
	}
	return lifecycle.MoveCase(ctx, e.Q, &c, "auto_resolved", nil, domain.ActionAutoResolved,
		map[string]any{"why": why}, e.Actor, e.Now)
}

// cascade re-runs the checks on a customer's open withdrawals, in this transaction, once per
// triggering event: a re-check can open no case that triggers another, and a repeat of the same
// trigger finds its row in cascades and does nothing.
func (e Env) cascade(ctx context.Context, customerID, trigger string) (int, error) {
	return recheck.Customer(ctx, recheck.Env{Q: e.Q, Now: e.Now, Actor: e.Actor, Policy: e.Policy, Narrator: e.Narrator},
		customerID, trigger)
}

// statusCaseRef keys the one grouped case for an unknown word. The eval's break opens one per
// fact instead.
func statusCaseRef(word string) string {
	if mutation.On("case_per_withdrawal") {
		return normalizeWord(word) + "|" + uuid.NewString()
	}
	return normalizeWord(word)
}
