package processor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Resolution is a person closing a processor case: what happened, the reason code, what was
// recovered, and why. The person is recorded as who adjusted it.
type Resolution struct {
	Outcome              string  `json:"outcome"`
	ReasonCode           *string `json:"reason_code"`
	AmountRecoveredCents *int64  `json:"amount_recovered_cents"`
	DepositID            *string `json:"deposit_id"` // For "matched": the deposit the row is about.
	Note                 string  `json:"note"`
}

// outcomes is what a person may close each case type as, and the audit action for each.
var outcomes = map[string]map[string]domain.AuditAction{
	"chargeback":          {"resolved": domain.ActionResolved, "written_off": domain.ActionWrittenOff},
	"decline":             {"resolved": domain.ActionResolved, "written_off": domain.ActionWrittenOff},
	"processor_unmatched": {"matched": domain.ActionMatched, "dismissed": domain.ActionDismissed},
	"processor_issue":     {"resolved": domain.ActionResolved, "dismissed": domain.ActionDismissed},
}

// OutcomesFor lists what a person may close a processor case of this kind as; none for an
// unknown status, which closes only by publishing a mapping.
func OutcomesFor(kind string) []string {
	names := []string{}
	for name := range outcomes[caseTypes[kind]] {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func (r Resolution) problems(c db.Case, subject db.ProcessorCase) []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	allowed := outcomes[c.CaseType]
	if _, ok := allowed[r.Outcome]; !ok {
		names := make([]string, 0, len(allowed))
		for name := range allowed {
			names = append(names, name)
		}
		slices.Sort(names)
		add("outcome", "invalid_outcome", fmt.Sprintf("A %s case closes as one of: %s.", c.CaseType, strings.Join(names, ", ")))
	}
	if note := strings.TrimSpace(r.Note); note == "" || len(note) > 2000 {
		add("note", "note_required", "Say what was done, in up to 2000 characters.")
	}
	if c.CaseType == "chargeback" || c.CaseType == "decline" {
		if r.ReasonCode == nil || strings.TrimSpace(*r.ReasonCode) == "" || len(*r.ReasonCode) > 64 {
			add("reason_code", "reason_code_required", "The resolution's reason code, up to 64 characters.")
		}
		switch {
		case r.AmountRecoveredCents == nil:
			add("amount_recovered_cents", "amount_required", "Whole cents recovered; 0 if nothing.")
		case *r.AmountRecoveredCents < 0 || (subject.AmountCents != nil && *r.AmountRecoveredCents > *subject.AmountCents):
			add("amount_recovered_cents", "invalid_amount", "From 0 to the disputed amount.")
		}
	}
	if r.Outcome == "matched" && (r.DepositID == nil || *r.DepositID == "") {
		add("deposit_id", "deposit_required", "Name the deposit this row is about.")
	}
	return problems
}

// Resolve closes a case its assignee has under review. A chargeback or decline closing lifts the
// hard stop on the customer's withdrawals through a re-check, never directly.
func (e Env) Resolve(ctx context.Context, id uuid.UUID, r Resolution) (db.Case, error) {
	c, err := e.Q.GetCaseForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Case{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No case with this ID."})
	}
	if err != nil {
		return db.Case{}, err
	}
	subject, err := store.Optional(e.Q.GetProcessorCase(ctx, id))
	if err != nil {
		return db.Case{}, err
	}
	if subject == nil || outcomes[c.CaseType] == nil {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "id", Code: "not_resolvable",
			Message: "Only chargeback, decline, unmatched and processor-issue cases are resolved here."})
	}
	if c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID || c.Status != "under_review" {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_resolve",
			Message: "Claim the case first; only its assignee resolves it, while it's under review."})
	}
	if problems := r.problems(c, *subject); len(problems) > 0 {
		return db.Case{}, domain.Invalid(problems...)
	}
	var matched *db.Deposit
	if r.Outcome == "matched" {
		deposit, err := store.Optional(e.Q.GetDepositForProcessor(ctx, *r.DepositID))
		if err != nil {
			return db.Case{}, err
		}
		if deposit == nil {
			return db.Case{}, domain.Invalid(domain.Problem{Field: "deposit_id", Code: "unknown_deposit", Message: "No deposit with this ID."})
		}
		matched = deposit
	}
	_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: id, Outcome: r.Outcome, ReasonCode: r.ReasonCode, AmountRecoveredCents: r.AmountRecoveredCents,
		DepositID: r.DepositID, Note: strings.TrimSpace(r.Note), ResolvedBy: e.Actor.ID, ResolvedAt: e.Now,
		Opening: c.Opening,
	})
	if err != nil {
		return db.Case{}, err
	}
	err = lifecycle.MoveCase(ctx, e.Q, &c, r.Outcome, c.AssigneeID, outcomes[c.CaseType][r.Outcome], map[string]any{
		"reason_code": r.ReasonCode, "amount_recovered_cents": r.AmountRecoveredCents, "deposit_id": r.DepositID,
		"note": strings.TrimSpace(r.Note),
	}, e.Actor, e.Now)
	if err != nil {
		return db.Case{}, err
	}
	if matched != nil {
		if err := e.applyMatch(ctx, *subject, *matched); err != nil {
			return db.Case{}, err
		}
	}
	if c.CustomerID != nil && (c.CaseType == "chargeback" || c.CaseType == "decline") {
		if _, err := e.cascade(ctx, *c.CustomerID, "resolution:"+id.String()); err != nil {
			return db.Case{}, err
		}
	}
	return c, nil
}

// applyMatch re-applies the unmatched row to the deposit a person chose, as a new fact that names
// the original: from here it is handled as if it had matched exactly.
func (e Env) applyMatch(ctx context.Context, subject db.ProcessorCase, deposit db.Deposit) error {
	if subject.OpenedByEvent == nil {
		return nil
	}
	original, err := e.Q.GetProcessorEvent(ctx, *subject.OpenedByEvent)
	if err != nil {
		return err
	}
	adapter, err := Lookup(original.Adapter)
	if err != nil {
		return err
	}
	current, err := Current(ctx, e.Q, adapter)
	if err != nil {
		return err
	}
	item := itemOf(original)
	meaning, known := current.Statuses.Meaning(KindDeposit, item.Status)
	var text *string
	if known {
		value := string(meaning)
		text = &value
	}
	event := db.InsertProcessorEventParams{
		Adapter: original.Adapter, FactKey: fmt.Sprintf("matched:%d", original.ID), ItemRef: original.ItemRef,
		TransactionID: original.TransactionID, Reference: original.Reference, RawStatus: original.RawStatus,
		Meaning: text, AmountCents: original.AmountCents, ReasonCode: original.ReasonCode,
		OccurredAt: original.OccurredAt, RemapsEventID: &original.ID, StatusMapVersion: current.Version,
		ItemHash: original.ItemHash,
	}
	_, err = e.applyToDeposit(ctx, original.Adapter, item, deposit, "person", known, meaning, event,
		Sighting{Source: "remap"}, Ack{})
	return err
}

func itemOf(fact db.ProcessorEvent) Item {
	item := Item{Kind: KindDeposit, ItemRef: fact.ItemRef, Status: fact.RawStatus, OccurredAt: fact.OccurredAt}
	if fact.TransactionID != nil {
		item.TransactionID = *fact.TransactionID
	}
	if fact.Reference != nil {
		item.Reference = *fact.Reference
	}
	if fact.AmountCents != nil {
		item.AmountCents = *fact.AmountCents
	}
	if fact.ReasonCode != nil {
		item.ReasonCode = *fact.ReasonCode
	}
	return item
}

// Published is what a status-map change did.
type Published struct {
	Adapter       string      `json:"adapter"`
	Version       int32       `json:"version"`
	Reapplied     int         `json:"facts_reapplied"`
	Rechecked     int         `json:"withdrawals_rechecked"`
	ResolvedCases []uuid.UUID `json:"resolved_cases"`
}

// PublishStatusMap adds words to an adapter's map, then re-applies every fact those words
// explain and re-runs every case linked to them. Only this re-run clears the hard stops; nothing
// is mapped automatically.
func (e Env) PublishStatusMap(ctx context.Context, adapter Adapter, change MapChange) (Published, error) {
	name := adapter.Info().Name
	if err := e.Q.LockKey(ctx, "status_map|"+name); err != nil {
		return Published{}, err
	}
	current, err := Current(ctx, e.Q, adapter)
	if err != nil {
		return Published{}, err
	}
	if problems := change.problems(current); len(problems) > 0 {
		if problems[0].Code == "stale_status_map" {
			return Published{}, domain.Conflict(problems...)
		}
		return Published{}, domain.Invalid(problems...)
	}
	row, next, err := publishMap(ctx, e.Q, current, change, e.Actor.ID, e.Now)
	if errors.Is(err, errStaleMap) {
		return Published{}, domain.Conflict(domain.Problem{Field: "based_on_version", Code: "stale_status_map",
			Message: "Someone published a change first; reload and re-apply."})
	}
	if err != nil {
		return Published{}, err
	}
	result := Published{Adapter: name, Version: row.Version}
	updated := CurrentMap{Adapter: name, Version: row.Version, Statuses: next}
	customers := map[string]bool{}
	for kind, entries := range change.Add {
		for word := range entries {
			reapplied, touched, err := e.reapply(ctx, adapter, updated, kind, word)
			if err != nil {
				return Published{}, err
			}
			result.Reapplied += reapplied
			for _, customer := range touched {
				customers[customer] = true
			}
		}
	}
	// The grouped cases close first: the re-run below reads them, and only it lifts the stops.
	resolved, err := e.resolveStatusCases(ctx, name, change, row)
	if err != nil {
		return Published{}, err
	}
	result.ResolvedCases = resolved
	// Every withdrawal linked to a resolved case is re-run, as well as every customer whose
	// facts were re-applied.
	for _, id := range resolved {
		linked, err := e.Q.LinkedCaseIDs(ctx, id)
		if err != nil {
			return Published{}, err
		}
		for _, linkedID := range linked {
			c, err := e.Q.GetCase(ctx, linkedID)
			if err != nil {
				return Published{}, err
			}
			if c.CustomerID != nil {
				customers[*c.CustomerID] = true
			}
		}
	}
	ordered := make([]string, 0, len(customers))
	for customer := range customers {
		ordered = append(ordered, customer)
	}
	slices.Sort(ordered)
	for _, customer := range ordered {
		rerun, err := e.cascade(ctx, customer, fmt.Sprintf("status_map:%s:v%d:%s", name, row.Version, customer))
		if err != nil {
			return Published{}, err
		}
		result.Rechecked += rerun
	}
	return result, nil
}

// reapply applies every unknown-status fact of one word under the new map, as a new fact naming
// the original. Payout callbacks go through provider.Receive again with the word's meaning.
func (e Env) reapply(ctx context.Context, adapter Adapter, updated CurrentMap, kind Kind, word string) (int, []string, error) {
	name := adapter.Info().Name
	count := 0
	var customers []string
	if kind == KindPayout {
		events, err := e.Q.UnknownPayoutEvents(ctx, db.UnknownPayoutEventsParams{Adapter: name, RawStatus: word})
		if err != nil {
			return 0, nil, err
		}
		for _, pe := range events {
			item := Item{Kind: KindPayout, ItemRef: pe.EventID, Reference: pe.ReportedWithdrawalID, Status: word, OccurredAt: pe.ReportedAt}
			if _, err := e.ReceivePayout(ctx, name, updated, item, fmt.Sprintf("remap:%d:v%d", pe.ID, updated.Version), pe.BodyHash); err != nil {
				return 0, nil, err
			}
			count++
		}
		return count, nil, nil
	}
	facts, err := e.Q.UnremappedUnknownEvents(ctx, db.UnremappedUnknownEventsParams{Adapter: name, RawStatus: word})
	if err != nil {
		return 0, nil, err
	}
	for _, fact := range facts {
		if fact.DepositID == nil {
			continue
		}
		deposit, err := e.Q.GetDepositForProcessor(ctx, *fact.DepositID)
		if err != nil {
			return 0, nil, err
		}
		meaning, _ := updated.Statuses.Meaning(KindDeposit, word)
		text := string(meaning)
		event := db.InsertProcessorEventParams{
			Adapter: name, FactKey: fmt.Sprintf("remap:%d:v%d", fact.ID, updated.Version), ItemRef: fact.ItemRef,
			TransactionID: fact.TransactionID, Reference: fact.Reference, RawStatus: fact.RawStatus, Meaning: &text,
			AmountCents: fact.AmountCents, ReasonCode: fact.ReasonCode, OccurredAt: fact.OccurredAt,
			RemapsEventID: &fact.ID, StatusMapVersion: updated.Version, ItemHash: fact.ItemHash,
		}
		matchedBy := "reference"
		if fact.TransactionID != nil {
			matchedBy = "transaction_id"
		}
		// The cascade runs once per customer below, after every fact is re-applied.
		item := itemOf(fact)
		ack, err := e.applyRemapped(ctx, name, item, deposit, matchedBy, meaning, event)
		if err != nil {
			return 0, nil, err
		}
		_ = ack
		count++
		customers = append(customers, deposit.CustomerID)
	}
	return count, customers, nil
}

// applyRemapped is applyToDeposit for a re-applied fact, without its own cascade: the publish
// re-runs each customer once.
func (e Env) applyRemapped(ctx context.Context, adapter string, item Item, deposit db.Deposit, matchedBy string,
	meaning Canonical, event db.InsertProcessorEventParams) (string, error) {
	if err := e.Q.LockKey(ctx, "deposit|"+deposit.ID); err != nil {
		return "", err
	}
	event.CustomerID, event.DepositID = &deposit.CustomerID, &deposit.ID
	state, err := e.depositState(ctx, deposit)
	if err != nil {
		return "", err
	}
	switch {
	case state == meaning:
		event.Outcome = "no_change"
	case slices.Contains(depositMoves[state], meaning):
		event.Outcome = "applied"
	default:
		event.Outcome = "refused_out_of_order"
	}
	stored, err := e.insertFact(ctx, event, adapter, Sighting{Source: "remap"})
	if err != nil || event.Outcome == "refused_out_of_order" {
		return event.Outcome, err
	}
	_, err = e.depositEffects(ctx, adapter, item, deposit, matchedBy, meaning, stored)
	return event.Outcome, err
}

// resolveStatusCases closes each grouped case whose word the change mapped, recording the
// publisher as the person who resolved it.
func (e Env) resolveStatusCases(ctx context.Context, adapter string, change MapChange, row db.ProcessorStatusMap) ([]uuid.UUID, error) {
	var resolved []uuid.UUID
	seen := map[string]bool{}
	for _, entries := range change.Add {
		for word := range entries {
			key := normalizeWord(word)
			if seen[key] {
				continue
			}
			seen[key] = true
			subject, err := store.Optional(e.Q.FindProcessorCase(ctx, db.FindProcessorCaseParams{
				Adapter: adapter, Kind: "status_unknown", ItemRef: key,
			}))
			if err != nil {
				return nil, err
			}
			if subject == nil {
				continue
			}
			c, err := e.Q.GetCaseForUpdate(ctx, subject.ID)
			if err != nil {
				return nil, err
			}
			if c.Status != "open" {
				continue
			}
			note := fmt.Sprintf("Mapped in %s status map v%d: %s", adapter, row.Version, change.Note)
			if len(note) > 2000 {
				note = note[:2000]
			}
			_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
				CaseID: c.ID, Outcome: "resolved", Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now,
				Opening: c.Opening,
			})
			if err != nil {
				return nil, err
			}
			err = lifecycle.MoveCase(ctx, e.Q, &c, "resolved", nil, domain.ActionStatusMapPublished,
				map[string]any{"version": row.Version, "word": word, "note": change.Note}, e.Actor, e.Now)
			if err != nil {
				return nil, err
			}
			resolved = append(resolved, c.ID)
		}
	}
	return resolved, nil
}
