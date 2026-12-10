package processor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"payoutreview/internal/actions"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/mutation"
	"payoutreview/internal/provider"
	"payoutreview/internal/store"
)

// Env is what processing needs, inside the caller's one transaction.
type Env struct {
	Q        *db.Queries
	Now      time.Time
	Actor    lifecycle.Actor // Who brought the fact: the processor, or the person who uploaded a report.
	Policy   func(context.Context) (investigation.Policy, error)
	Narrator investigation.Narrator
}

// Sighting is where a fact was seen.
type Sighting struct {
	Source         string // "webhook" or "report"
	WebhookEventID string
	ReportID       *int64
	Row            int
}

// CaseRef names a case an item opened or touched.
type CaseRef struct {
	ID   uuid.UUID `json:"id"`
	Kind string    `json:"kind"`
}

// Ack is what happened to one reported item.
type Ack struct {
	Kind      Kind      `json:"kind"`
	ItemRef   string    `json:"item_ref"`
	Status    string    `json:"status"`
	Meaning   *string   `json:"meaning"` // Null when the word isn't in the status map.
	Outcome   string    `json:"outcome"`
	Duplicate bool      `json:"duplicate"` // Already on file: nothing was applied again.
	Cases     []CaseRef `json:"cases"`
	Rerun     int       `json:"withdrawals_rechecked"`
	FactID    *int64    `json:"fact_id,omitempty"`
}

// Receive takes one item from a webhook or a report row. Deposits become facts and cases here;
// payouts go through provider.Receive, unchanged, so a payout is still paid only when confirmed.
func (e Env) Receive(ctx context.Context, adapter Adapter, item Item, seen Sighting) (Ack, error) {
	if problems := item.problems(); len(problems) > 0 {
		return Ack{}, domain.Invalid(problems...)
	}
	current, err := Current(ctx, e.Q, adapter)
	if err != nil {
		return Ack{}, err
	}
	if err := e.heardFrom(ctx, adapter.Info().Name); err != nil {
		return Ack{}, err
	}
	if item.Kind == KindPayout {
		eventID := adapter.Info().Name + ":" + item.EventID
		if seen.Source == "report" {
			eventID = "report:" + adapter.Info().Name + ":" + item.factKey()
		}
		return e.ReceivePayout(ctx, adapter.Info().Name, current, item, eventID, item.hash())
	}
	return e.receiveDeposit(ctx, adapter.Info().Name, current, item, seen)
}

// ReceivePayout applies a payout callback through provider.Receive. A word the status map
// doesn't have is recorded and refused there, and grouped here into one case per word.
func (e Env) ReceivePayout(ctx context.Context, adapter string, current CurrentMap, item Item, eventID, bodyHash string) (Ack, error) {
	meaning, known := current.Statuses.Meaning(KindPayout, item.Status)
	word := item.Status
	if known {
		word = providerWords[meaning]
	}
	var failureCode *string
	if item.ReasonCode != "" {
		failureCode = &item.ReasonCode
	}
	ack, err := provider.Receive(ctx, e.Q, provider.Event{
		EventID: eventID, WithdrawalID: item.Reference, Status: word, FailureCode: failureCode,
		OccurredAt: item.OccurredAt, Adapter: adapter, RawStatus: item.Status,
	}, bodyHash, e.Actor.TraceID, e.Now)
	if err != nil {
		return Ack{}, err
	}
	result := Ack{Kind: KindPayout, ItemRef: item.ItemRef, Status: item.Status, Outcome: string(ack.Outcome), Duplicate: ack.Duplicate}
	if known {
		text := string(meaning)
		result.Meaning = &text
	}
	if ack.Duplicate {
		return result, nil
	}
	withdrawalID, parseErr := uuid.Parse(item.Reference)
	switch {
	case ack.Outcome == domain.ProviderRefusedUnknownStatus:
		group, err := e.statusCase(ctx, adapter, item.Status, KindPayout)
		if err != nil {
			return Ack{}, err
		}
		result.Cases = append(result.Cases, CaseRef{ID: group.ID, Kind: group.Kind})
		if parseErr == nil {
			if err := e.link(ctx, group.ID, withdrawalID, "blocked_by_status"); err != nil {
				return Ack{}, err
			}
		}
	case ack.Outcome == domain.ProviderApplied && parseErr == nil:
		// The event the missing-event case was waiting for has arrived.
		if err := e.closeMissing(ctx, "payout:"+withdrawalID.String(), "The processor reported "+item.Status+"."); err != nil {
			return Ack{}, err
		}
	}
	return result, nil
}

// depositMoves is the processor's own order for a deposit. A status that isn't a move from the
// current one (settled, then pending) is recorded and refused, never applied.
var depositMoves = map[Canonical][]Canonical{
	"":                 {DepositPending, DepositSettled, DepositDeclined, DepositReturned, DepositChargedBack},
	DepositPending:     {DepositSettled, DepositDeclined, DepositReturned},
	DepositSettled:     {DepositChargedBack, DepositReturned},
	DepositChargedBack: {ChargebackReversed},
	ChargebackReversed: {DepositChargedBack},
	DepositDeclined:    {},
	DepositReturned:    {},
}

// fromOperator reads the operator's own deposit status as the processor's starting state.
var fromOperator = map[string]Canonical{
	"pending": DepositPending, "settled": DepositSettled, "charged_back": DepositChargedBack, "reversed": DepositReturned,
}

func (e Env) receiveDeposit(ctx context.Context, adapter string, current CurrentMap, item Item, seen Sighting) (Ack, error) {
	fact := item.factKey()
	if err := e.Q.LockKey(ctx, adapter+"|fact|"+fact); err != nil {
		return Ack{}, err
	}
	result := Ack{Kind: KindDeposit, ItemRef: item.ItemRef, Status: item.Status}
	if seen.Source == "webhook" {
		// A retried webhook: the same event ID with the same content changes nothing.
		earlier, err := store.Optional(e.Q.GetWebhookSighting(ctx, db.GetWebhookSightingParams{
			Adapter: adapter, WebhookEventID: &seen.WebhookEventID,
		}))
		if err != nil {
			return Ack{}, err
		}
		if earlier != nil {
			return e.duplicateOf(ctx, earlier.EventID, item, result, true)
		}
	}
	if existing, err := store.Optional(e.Q.GetProcessorEventByFact(ctx, db.GetProcessorEventByFactParams{
		Adapter: adapter, FactKey: fact,
	})); err != nil {
		return Ack{}, err
	} else if existing != nil {
		// The same fact from another source (the report after the webhook): one fact, one case.
		if err := e.sight(ctx, existing.ID, adapter, seen); err != nil {
			return Ack{}, err
		}
		return e.duplicateOf(ctx, existing.ID, item, result, false)
	}

	meaning, known := current.Statuses.Meaning(KindDeposit, item.Status)
	if !known && mutation.On("unknown_settled") { // Eval break: guess the unknown word means settled.
		meaning, known = DepositSettled, true
	}
	if known {
		text := string(meaning)
		result.Meaning = &text
	}
	deposit, matchedBy, err := e.match(ctx, adapter, item)
	if err != nil {
		return Ack{}, err
	}
	event := db.InsertProcessorEventParams{
		Adapter: adapter, FactKey: fact, ItemRef: item.ItemRef, TransactionID: optional(item.TransactionID),
		Reference: optional(item.Reference), RawStatus: item.Status, Meaning: result.Meaning,
		AmountCents: optionalCents(item.AmountCents), ReasonCode: optional(item.ReasonCode),
		OccurredAt: item.OccurredAt, StatusMapVersion: current.Version, ItemHash: item.hash(),
	}
	if deposit == nil {
		event.Outcome = "unmatched"
		stored, err := e.insertFact(ctx, event, adapter, seen)
		if err != nil {
			return Ack{}, err
		}
		unmatched, err := e.unmatchedCase(ctx, adapter, item, stored)
		if err != nil {
			return Ack{}, err
		}
		result.Outcome, result.FactID = "unmatched", &stored.ID
		result.Cases = append(result.Cases, CaseRef{ID: unmatched.ID, Kind: unmatched.Kind})
		return result, nil
	}
	return e.applyToDeposit(ctx, adapter, item, *deposit, matchedBy, known, meaning, event, seen, result)
}

// applyToDeposit records a matched fact and does what it means: opens or closes cases, and
// re-checks the customer's open withdrawals.
func (e Env) applyToDeposit(ctx context.Context, adapter string, item Item, deposit db.Deposit, matchedBy string,
	known bool, meaning Canonical, event db.InsertProcessorEventParams, seen Sighting, result Ack) (Ack, error) {
	if err := e.Q.LockKey(ctx, "deposit|"+deposit.ID); err != nil {
		return Ack{}, err
	}
	event.CustomerID, event.DepositID = &deposit.CustomerID, &deposit.ID
	if !known {
		event.Outcome = "unknown_status"
		stored, err := e.insertFact(ctx, event, adapter, seen)
		if err != nil {
			return Ack{}, err
		}
		group, err := e.statusCase(ctx, adapter, item.Status, KindDeposit)
		if err != nil {
			return Ack{}, err
		}
		result.Outcome, result.FactID = "unknown_status", &stored.ID
		result.Cases = append(result.Cases, CaseRef{ID: group.ID, Kind: group.Kind})
		// The re-run links each blocked withdrawal to the grouped case (investigation.Record).
		result.Rerun, err = e.cascade(ctx, deposit.CustomerID, fmt.Sprintf("fact:%d", stored.ID))
		return result, err
	}

	state, err := e.depositState(ctx, deposit)
	if err != nil {
		return Ack{}, err
	}
	switch {
	case state == meaning:
		event.Outcome = "no_change"
	case slices.Contains(depositMoves[state], meaning):
		event.Outcome = "applied"
	default:
		event.Outcome = "refused_out_of_order"
	}
	stored, err := e.insertFact(ctx, event, adapter, seen)
	if err != nil {
		return Ack{}, err
	}
	result.Outcome, result.FactID = event.Outcome, &stored.ID
	if event.Outcome == "refused_out_of_order" {
		return result, nil
	}
	opened, err := e.depositEffects(ctx, adapter, item, deposit, matchedBy, meaning, stored)
	if err != nil {
		return Ack{}, err
	}
	result.Cases = append(result.Cases, opened...)
	if event.Outcome == "applied" {
		if meaning != DepositPending {
			if err := e.closeMissing(ctx, "deposit:"+deposit.ID, "The processor reported "+item.Status+"."); err != nil {
				return Ack{}, err
			}
		}
		result.Rerun, err = e.cascade(ctx, deposit.CustomerID, fmt.Sprintf("fact:%d", stored.ID))
		if err != nil {
			return Ack{}, err
		}
		// A decline or chargeback proposes rejecting the customer's pending withdrawals. Only
		// proposes: a named reviewer approves it, on this evidence (internal/actions).
		for _, ref := range opened {
			if ref.Kind != "chargeback" && ref.Kind != "decline" {
				continue
			}
			proposer := actions.Env{Q: e.Q, Now: e.Now, Actor: lifecycle.Actor{ID: actions.Worker.ID, TraceID: e.Actor.TraceID}}
			if _, err := proposer.ProposeRejectPending(ctx, ref.ID, deposit.CustomerID); err != nil {
				return Ack{}, err
			}
		}
	}
	return result, err
}

// depositEffects opens a chargeback or decline case, or closes chargebacks the processor
// reversed. A second dispute on an already charged-back deposit still opens its own case.
func (e Env) depositEffects(ctx context.Context, adapter string, item Item, deposit db.Deposit,
	matchedBy string, meaning Canonical, fact db.ProcessorEvent) ([]CaseRef, error) {
	var refs []CaseRef
	switch meaning {
	case DepositChargedBack, DepositDeclined, DepositReturned:
		kind := "decline"
		if meaning == DepositChargedBack {
			kind = "chargeback"
		}
		amount := item.AmountCents
		if amount == 0 {
			amount = deposit.AmountCents
		}
		c, created, err := e.openCase(ctx, newCase{
			adapter: adapter, kind: kind, itemRef: item.ItemRef, customerID: &deposit.CustomerID,
			depositID: &deposit.ID, amount: &amount, depositAmount: &deposit.AmountCents,
			reason: optional(item.ReasonCode), rawStatus: &item.Status, matchedBy: &matchedBy, event: &fact.ID,
			details: map[string]any{
				"partial":        amount < deposit.AmountCents,
				"transaction_id": item.TransactionID, "reference": item.Reference,
				"occurred_at": item.OccurredAt,
			},
		})
		if err != nil {
			return nil, err
		}
		refs = append(refs, CaseRef{ID: c.ID, Kind: c.Kind})
		if created && meaning == DepositChargedBack {
			late, err := e.chargedBackAfterPayout(ctx, adapter, deposit, c)
			if err != nil {
				return nil, err
			}
			refs = append(refs, late...)
		}
	case ChargebackReversed:
		open, err := e.Q.OpenDisputeCasesForDeposit(ctx, &deposit.ID)
		if err != nil {
			return nil, err
		}
		for _, row := range open {
			if row.ProcessorCase.Kind != "chargeback" {
				continue
			}
			c, err := e.Q.GetCaseForUpdate(ctx, row.ProcessorCase.ID)
			if err != nil {
				return nil, err
			}
			err = lifecycle.MoveCase(ctx, e.Q, &c, "reversed_by_processor", nil, domain.ActionReversedByProcessor,
				map[string]any{"fact_id": fact.ID, "status": item.Status}, e.Actor, e.Now)
			if err != nil {
				return nil, err
			}
			refs = append(refs, CaseRef{ID: c.ID, Kind: row.ProcessorCase.Kind})
		}
	}
	return refs, nil
}

// chargedBackAfterPayout: money funded by this deposit already went out. One urgent case per
// withdrawal for the risk lead, and a reconciliation finding on the withdrawal itself.
func (e Env) chargedBackAfterPayout(ctx context.Context, adapter string, deposit db.Deposit, chargeback db.ProcessorCase) ([]CaseRef, error) {
	decided, err := e.Q.DecidedWithdrawalsSince(ctx, db.DecidedWithdrawalsSinceParams{
		CustomerID: deposit.CustomerID, RequestedAt: deposit.CreatedAt,
	})
	if err != nil {
		return nil, err
	}
	var refs []CaseRef
	for _, w := range decided {
		withdrawalID := w.ID
		message := fmt.Sprintf("Deposit %s was charged back after withdrawal %s was %s.", deposit.ID, w.ExternalReference, w.Status)
		c, _, err := e.openCase(ctx, newCase{
			adapter: adapter, kind: "charged_back_after_payout", itemRef: w.ID.String() + "|" + chargeback.ItemRef,
			customerID: &deposit.CustomerID, depositID: &deposit.ID, withdrawalID: &withdrawalID,
			amount: &w.AmountCents, urgent: true,
			details: map[string]any{"message": message, "chargeback_case": chargeback.ID, "withdrawal_status": w.Status},
		})
		if err != nil {
			return nil, err
		}
		refs = append(refs, CaseRef{ID: c.ID, Kind: c.Kind})
		if err := e.link(ctx, c.ID, w.ID, "opened_from"); err != nil {
			return nil, err
		}
		finding, err := store.Optional(e.Q.InsertFinding(ctx, db.InsertFindingParams{
			WithdrawalID: w.ID, Kind: domain.FindingChargedBackAfterPayout, StatusAtDetection: w.Status,
			Message: message, DetectedAt: e.Now,
		}))
		if err != nil {
			return nil, err
		}
		if finding != nil {
			err = lifecycle.Record(ctx, e.Q, w.ID, e.Actor, domain.ActionMismatchFlagged,
				map[string]any{"kind": domain.FindingChargedBackAfterPayout, "message": message, "case_id": c.ID})
			if err != nil {
				return nil, err
			}
		}
	}
	return refs, nil
}

// depositState is the processor's last applied state for the deposit, or the operator's own
// status when the processor hasn't reported on it yet.
func (e Env) depositState(ctx context.Context, deposit db.Deposit) (Canonical, error) {
	latest, err := store.Optional(e.Q.LatestAppliedDepositEvent(ctx, &deposit.ID))
	if err != nil {
		return "", err
	}
	if latest != nil && latest.Meaning != nil {
		return Canonical(*latest.Meaning), nil
	}
	return fromOperator[deposit.Status], nil
}

// match finds the deposit an item is about: by the processor's transaction ID, then by our own
// reference. Nothing looser links automatically; a near match goes to a person.
func (e Env) match(ctx context.Context, adapter string, item Item) (*db.Deposit, string, error) {
	if item.TransactionID != "" {
		deposit, err := store.Optional(e.Q.DepositByTransaction(ctx, db.DepositByTransactionParams{
			Processor: &adapter, ProcessorTransactionID: &item.TransactionID,
		}))
		if err != nil || deposit != nil {
			return deposit, "transaction_id", err
		}
	}
	if item.Reference != "" {
		deposit, err := store.Optional(e.Q.GetDepositForProcessor(ctx, item.Reference))
		if err != nil || deposit != nil {
			return deposit, "reference", err
		}
	}
	return nil, "", nil
}

func (e Env) insertFact(ctx context.Context, event db.InsertProcessorEventParams, adapter string, seen Sighting) (db.ProcessorEvent, error) {
	stored, err := e.Q.InsertProcessorEvent(ctx, event)
	if err != nil {
		return db.ProcessorEvent{}, fmt.Errorf("record processor fact: %w", err)
	}
	return stored, e.sight(ctx, stored.ID, adapter, seen)
}

func (e Env) sight(ctx context.Context, factID int64, adapter string, seen Sighting) error {
	params := db.InsertSightingParams{EventID: factID, Adapter: adapter, Source: seen.Source, ReportID: seen.ReportID}
	if seen.Source == "webhook" {
		params.WebhookEventID = &seen.WebhookEventID
	}
	if seen.Source == "report" {
		row := int32(seen.Row)
		params.ReportRow = &row
	}
	_, err := store.Optional(e.Q.InsertSighting(ctx, params))
	return err
}

// duplicateOf answers a fact already on file: the first outcome, nothing applied again. A retried
// webhook (sameEvent) must carry the same content: the same event ID with different content is a
// conflict, as on /provider/events. The same fact from a report may differ in detail and is fine.
func (e Env) duplicateOf(ctx context.Context, factID int64, item Item, result Ack, sameEvent bool) (Ack, error) {
	fact, err := e.Q.GetProcessorEvent(ctx, factID)
	if err != nil {
		return Ack{}, err
	}
	if sameEvent && fact.ItemHash != item.hash() {
		return Ack{}, domain.Conflict(domain.Problem{
			Field: "event_id", Code: "event_id_reused", Message: "This event ID was already sent with different content.",
		})
	}
	result.Outcome, result.Duplicate, result.Meaning, result.FactID = fact.Outcome, true, fact.Meaning, &fact.ID
	return result, nil
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func optionalCents(cents int64) *int64 {
	if cents == 0 {
		return nil
	}
	return &cents
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
