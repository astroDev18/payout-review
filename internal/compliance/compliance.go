// Package compliance serves Finance and Compliance. Everything here is read-only.
package compliance

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/views"
)

type DecisionRecord struct {
	views.Decision
	WithdrawalID      uuid.UUID             `json:"withdrawal_id"`
	ExternalReference string                `json:"external_reference"`
	CustomerID        string                `json:"customer_id"`
	AmountCents       int64                 `json:"amount_cents"`
	Recommendation    domain.Recommendation `json:"recommendation"`
}

// Decisions lists every human decision, newest first, with the recommendation it was made against.
func Decisions(ctx context.Context, q *db.Queries, limit, offset int32) ([]DecisionRecord, error) {
	rows, err := q.ListDecisions(ctx, db.ListDecisionsParams{Limit: limit, Offset: offset})
	if err != nil {
		return nil, err
	}
	records := make([]DecisionRecord, 0, len(rows))
	for _, row := range rows {
		decision, err := views.LoadDecision(ctx, q, row.Decision)
		if err != nil {
			return nil, err
		}
		records = append(records, DecisionRecord{
			Decision:          decision,
			WithdrawalID:      row.Decision.CaseID,
			ExternalReference: row.ExternalReference,
			CustomerID:        row.CustomerID,
			AmountCents:       row.AmountCents,
			Recommendation:    row.Recommendation,
		})
	}
	return records, nil
}

type AuditEvent struct {
	Action     domain.AuditAction `json:"action"`
	ActorID    string             `json:"actor_id"`
	ActorRole  domain.Role        `json:"actor_role"`
	TraceID    uuid.UUID          `json:"trace_id"`
	Details    json.RawMessage    `json:"details"`
	OccurredAt time.Time          `json:"occurred_at"`
}

type AuditTrail struct {
	Withdrawal      views.Investigation    `json:"withdrawal"`
	Events          []AuditEvent           `json:"events"`
	Recommendations []views.Recommendation `json:"recommendations"`
	ProviderEvents  []views.ProviderEvent  `json:"provider_events"`
}

// Trail is every step for one withdrawal, in order: who did what, and when.
func Trail(ctx context.Context, q *db.Queries, id uuid.UUID) (AuditTrail, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, q, id, false)
	if err != nil {
		return AuditTrail{}, err
	}
	trail := AuditTrail{Events: []AuditEvent{}, Recommendations: []views.Recommendation{}}
	if trail.Withdrawal, err = views.BuildInvestigation(ctx, q, withdrawal); err != nil {
		return AuditTrail{}, err
	}
	events, err := q.ListAuditEvents(ctx, id)
	if err != nil {
		return AuditTrail{}, err
	}
	for _, row := range events {
		trail.Events = append(trail.Events, AuditEvent{
			Action: row.AuditEvent.Action, ActorID: row.AuditEvent.ActorID, ActorRole: row.ActorRole,
			TraceID: row.AuditEvent.TraceID, Details: row.AuditEvent.Details, OccurredAt: row.AuditEvent.OccurredAt,
		})
	}
	recommendations, err := q.ListRecommendations(ctx, id)
	if err != nil {
		return AuditTrail{}, err
	}
	for _, row := range recommendations {
		recommendation, err := views.RecommendationOf(row)
		if err != nil {
			return AuditTrail{}, err
		}
		trail.Recommendations = append(trail.Recommendations, recommendation)
	}
	providerEvents, err := q.ListProviderEvents(ctx, &id)
	if err != nil {
		return AuditTrail{}, err
	}
	trail.ProviderEvents = views.ProviderEventsOf(providerEvents)
	return trail, nil
}

type SARCandidate struct {
	WithdrawalID      uuid.UUID               `json:"withdrawal_id"`
	ExternalReference string                  `json:"external_reference"`
	CustomerID        string                  `json:"customer_id"`
	AmountCents       int64                   `json:"amount_cents"`
	Status            domain.WithdrawalStatus `json:"status"`
	SARReasons        []string                `json:"sar_reasons"`
	FirstFlaggedAt    time.Time               `json:"first_flagged_at"`
}

// SARCandidates lists withdrawals any investigation flagged for a possible Suspicious Activity
// Report. Compliance decides whether to file; this service never does.
func SARCandidates(ctx context.Context, q *db.Queries, limit, offset int32) ([]SARCandidate, error) {
	rows, err := q.SarCandidates(ctx, db.SarCandidatesParams{Limit: limit, Offset: offset})
	if err != nil {
		return nil, err
	}
	candidates := make([]SARCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, SARCandidate{
			WithdrawalID:      row.WithdrawalCase.ID,
			ExternalReference: row.WithdrawalCase.ExternalReference,
			CustomerID:        row.WithdrawalCase.CustomerID,
			AmountCents:       row.WithdrawalCase.AmountCents,
			Status:            row.WithdrawalCase.Status,
			SARReasons:        row.Reasons,
			FirstFlaggedAt:    row.FirstFlaggedAt,
		})
	}
	return candidates, nil
}
