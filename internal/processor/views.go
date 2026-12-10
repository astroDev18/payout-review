package processor

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// The API's view of processor records: the stored rows, with stable JSON names.

type CaseSubject struct {
	ID                  uuid.UUID       `json:"id"`
	Adapter             string          `json:"adapter"`
	Kind                string          `json:"kind"`
	ItemRef             string          `json:"item_ref"`
	DepositID           *string         `json:"deposit_id"`
	WithdrawalID        *uuid.UUID      `json:"withdrawal_id"`
	AmountCents         *int64          `json:"amount_cents"`
	DepositAmountCents  *int64          `json:"deposit_amount_cents"`
	ProcessorReasonCode *string         `json:"processor_reason_code"`
	RawStatus           *string         `json:"raw_status"`
	MatchedBy           *string         `json:"matched_by"` // transaction_id, reference or person.
	Urgent              bool            `json:"urgent"`
	Details             json.RawMessage `json:"details"`
	OpenedByFact        *int64          `json:"opened_by_fact"`
}

func SubjectOf(p db.ProcessorCase) CaseSubject {
	return CaseSubject{
		ID: p.ID, Adapter: p.Adapter, Kind: p.Kind, ItemRef: p.ItemRef, DepositID: p.DepositID,
		WithdrawalID: p.WithdrawalID, AmountCents: p.AmountCents, DepositAmountCents: p.DepositAmountCents,
		ProcessorReasonCode: p.ProcessorReasonCode, RawStatus: p.RawStatus, MatchedBy: p.MatchedBy,
		Urgent: p.Urgent, Details: p.Details, OpenedByFact: p.OpenedByEvent,
	}
}

// Fact is one thing a processor said, and what was done with it.
type Fact struct {
	ID               int64      `json:"id"`
	Adapter          string     `json:"adapter"`
	ItemRef          string     `json:"item_ref"`
	TransactionID    *string    `json:"transaction_id"`
	Reference        *string    `json:"reference"`
	RawStatus        string     `json:"raw_status"`
	Meaning          *string    `json:"meaning"`
	AmountCents      *int64     `json:"amount_cents"`
	ReasonCode       *string    `json:"reason_code"`
	OccurredAt       time.Time  `json:"occurred_at"`
	CustomerID       *string    `json:"customer_id"`
	DepositID        *string    `json:"deposit_id"`
	Outcome          string     `json:"outcome"`
	Reapplies        *int64     `json:"reapplies_fact"` // A re-application after a mapping or a person's match.
	StatusMapVersion int32      `json:"status_map_version"`
	RecordedAt       time.Time  `json:"recorded_at"`
	WithdrawalID     *uuid.UUID `json:"withdrawal_id"`
}

func FactOf(e db.ProcessorEvent) Fact {
	return Fact{
		ID: e.ID, Adapter: e.Adapter, ItemRef: e.ItemRef, TransactionID: e.TransactionID, Reference: e.Reference,
		RawStatus: e.RawStatus, Meaning: e.Meaning, AmountCents: e.AmountCents, ReasonCode: e.ReasonCode,
		OccurredAt: e.OccurredAt, CustomerID: e.CustomerID, DepositID: e.DepositID, Outcome: e.Outcome,
		Reapplies: e.RemapsEventID, StatusMapVersion: e.StatusMapVersion, RecordedAt: e.RecordedAt,
		WithdrawalID: e.WithdrawalID,
	}
}

// ResolutionRecord is how a person closed a case: who adjusted it, the code, the amount.
type ResolutionRecord struct {
	Outcome              string    `json:"outcome"`
	ReasonCode           *string   `json:"reason_code"`
	AmountRecoveredCents *int64    `json:"amount_recovered_cents"`
	DepositID            *string   `json:"deposit_id"`
	Note                 string    `json:"note"`
	ResolvedBy           string    `json:"resolved_by"`
	ResolvedAt           time.Time `json:"resolved_at"`
}

func ResolutionOf(r db.CaseResolution) ResolutionRecord {
	return ResolutionRecord{
		Outcome: r.Outcome, ReasonCode: r.ReasonCode, AmountRecoveredCents: r.AmountRecoveredCents,
		DepositID: r.DepositID, Note: r.Note, ResolvedBy: r.ResolvedBy, ResolvedAt: r.ResolvedAt,
	}
}

type CaseEvent struct {
	Action     domain.AuditAction `json:"action"`
	ActorID    string             `json:"actor_id"`
	TraceID    uuid.UUID          `json:"trace_id"`
	Details    json.RawMessage    `json:"details"`
	OccurredAt time.Time          `json:"occurred_at"`
}

func EventOf(a db.AuditEvent) CaseEvent {
	return CaseEvent{Action: a.Action, ActorID: a.ActorID, TraceID: a.TraceID, Details: a.Details, OccurredAt: a.OccurredAt}
}
