// Package views shapes withdrawals for the audiences that may see the full investigation:
// reviewers, ops admins and compliance. Support and customers have their own, narrower views.
package views

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/store"
)

type Recommendation struct {
	ID            int64                       `json:"id"`
	Outcome       domain.Recommendation       `json:"outcome"`
	PolicyVersion string                      `json:"policy_version"`
	Checks        []investigation.CheckResult `json:"checks"`
	SARReasons    []string                    `json:"sar_reasons"`
	Narrative     *string                     `json:"narrative"` // Advisory text from the LLM step.
	CreatedAt     time.Time                   `json:"created_at"`
}

type Decision struct {
	ID               int64                  `json:"id"`
	Outcome          domain.DecisionOutcome `json:"outcome"`
	RecommendationID int64                  `json:"recommendation_id"`
	Overrode         bool                   `json:"overrode"`
	Note             *string                `json:"note"`
	// Who approved: a named person, or (autonomy level 3, off) a signed policy version. Never both.
	DecidedBy           *string   `json:"decided_by"`
	ApprovedUnderPolicy *int64    `json:"approved_under_policy"`
	DecidedAt           time.Time `json:"decided_at"`
	// The procedure versions the reviewer had on screen when they decided.
	ProcedureVersionIDs []int64 `json:"procedure_version_ids"`
}

type Summary struct {
	ID                uuid.UUID               `json:"id"`
	ExternalReference string                  `json:"external_reference"`
	CustomerID        string                  `json:"customer_id"`
	AmountCents       int64                   `json:"amount_cents"`
	Currency          string                  `json:"currency"`
	Status            domain.WithdrawalStatus `json:"status"`
	ReviewerID        *string                 `json:"reviewer_id"`
	RequestedAt       time.Time               `json:"requested_at"`
	CustomerRequested time.Time               `json:"customer_requested_at"` // The customer's wait runs from here.
	StatusChangedAt   time.Time               `json:"status_changed_at"`
	Recommendation    domain.Recommendation   `json:"recommendation"`
	SARReasons        []string                `json:"sar_reasons"` // So the queue shows Compliance flags.
}

type Investigation struct {
	ID                uuid.UUID               `json:"id"`
	ExternalReference string                  `json:"external_reference"`
	CustomerID        string                  `json:"customer_id"`
	PayoutMethodID    string                  `json:"payout_method_id"`
	AmountCents       int64                   `json:"amount_cents"`
	Currency          string                  `json:"currency"`
	Status            domain.WithdrawalStatus `json:"status"`
	ReviewerID        *string                 `json:"reviewer_id"`
	RequestedAt       time.Time               `json:"requested_at"`
	CustomerRequested time.Time               `json:"customer_requested_at"`
	StatusChangedAt   time.Time               `json:"status_changed_at"`
	Recommendation    *Recommendation         `json:"recommendation"`
	CanBeApproved     bool                    `json:"can_be_approved"` // False while any hard stop stands.
	Decision          *Decision               `json:"decision"`
	Customer          CustomerContext         `json:"customer"`
	// One entry per reason on the latest recommendation, with its written procedure or none.
	Procedures []ReasonProcedure `json:"procedures"`
	// Up to 5 decided cases that gave the same reasons, most reasons in common first.
	SimilarCases []SimilarCase `json:"similar_cases"`
}

func BuildInvestigation(ctx context.Context, q *db.Queries, w db.WithdrawalCase) (Investigation, error) {
	view := Investigation{
		ID:                w.ID,
		ExternalReference: w.ExternalReference,
		CustomerID:        w.CustomerID,
		PayoutMethodID:    w.PayoutMethodID,
		AmountCents:       w.AmountCents,
		Currency:          w.Currency,
		Status:            w.Status,
		ReviewerID:        w.ReviewerID,
		RequestedAt:       w.RequestedAt,
		CustomerRequested: w.CustomerRequestedAt,
		StatusChangedAt:   w.StatusChangedAt,
	}
	customer, err := buildCustomerContext(ctx, q, w)
	if err != nil {
		return view, err
	}
	view.Customer = customer
	latest, err := store.Optional(q.LatestRecommendation(ctx, w.ID))
	if err != nil {
		return view, fmt.Errorf("load recommendation: %w", err)
	}
	if latest != nil {
		recommendation, err := RecommendationOf(*latest)
		if err != nil {
			return view, err
		}
		view.Recommendation = &recommendation
		view.CanBeApproved = !hasHardStop(recommendation.Checks)
	}
	view.Procedures, view.SimilarCases = []ReasonProcedure{}, []SimilarCase{}
	if view.Recommendation != nil {
		if view.Procedures, err = ShownProcedures(ctx, q, view.Recommendation.Checks); err != nil {
			return view, err
		}
		if view.SimilarCases, err = similarCases(ctx, q, w.ID, view.Procedures); err != nil {
			return view, err
		}
	}
	decision, err := store.Optional(q.GetDecision(ctx, w.ID))
	if err != nil {
		return view, fmt.Errorf("load decision: %w", err)
	}
	if decision != nil {
		out, err := LoadDecision(ctx, q, *decision)
		if err != nil {
			return view, err
		}
		view.Decision = &out
	}
	return view, nil
}

// LoadDecision is a decision with the procedure versions recorded against it.
func LoadDecision(ctx context.Context, q *db.Queries, d db.Decision) (Decision, error) {
	out := DecisionOf(d)
	ids, err := q.DecisionProcedureIDs(ctx, d.ID)
	if err != nil {
		return Decision{}, fmt.Errorf("load decision procedures: %w", err)
	}
	if ids != nil {
		out.ProcedureVersionIDs = ids
	}
	return out, nil
}

func RecommendationOf(r db.Recommendation) (Recommendation, error) {
	checks, err := investigation.StoredResults(r)
	if err != nil {
		return Recommendation{}, err
	}
	return Recommendation{
		ID:            r.ID,
		Outcome:       r.Outcome,
		PolicyVersion: r.PolicyVersion,
		Checks:        checks,
		SARReasons:    r.SarReasons,
		Narrative:     r.Narrative,
		CreatedAt:     r.CreatedAt,
	}, nil
}

func DecisionOf(d db.Decision) Decision {
	return Decision{
		ID:               d.ID,
		Outcome:          d.Outcome,
		RecommendationID: d.RecommendationID,
		Overrode:         d.Overrode,
		Note:             d.Note,
		DecidedBy:        d.DecidedBy,
		DecidedAt:        d.DecidedAt,

		ApprovedUnderPolicy: d.ApprovedUnderPolicy,
		ProcedureVersionIDs: []int64{},
	}
}

func SummaryOf(w db.WithdrawalCase, recommendation domain.Recommendation, sarReasons []string) Summary {
	return Summary{
		ID:                w.ID,
		ExternalReference: w.ExternalReference,
		CustomerID:        w.CustomerID,
		AmountCents:       w.AmountCents,
		Currency:          w.Currency,
		Status:            w.Status,
		ReviewerID:        w.ReviewerID,
		RequestedAt:       w.RequestedAt,
		CustomerRequested: w.CustomerRequestedAt,
		StatusChangedAt:   w.StatusChangedAt,
		Recommendation:    recommendation,
		SARReasons:        sarReasons,
	}
}

func hasHardStop(checks []investigation.CheckResult) bool {
	for _, check := range checks {
		for _, reason := range check.Reasons {
			if !reason.Overridable {
				return true
			}
		}
	}
	return false
}

// ProviderEvent is a callback as the provider sent it, and what we did with it.
type ProviderEvent struct {
	EventID              string                      `json:"event_id"`
	WithdrawalID         *uuid.UUID                  `json:"withdrawal_id"`
	ReportedWithdrawalID string                      `json:"reported_withdrawal_id"`
	ReportedStatus       string                      `json:"reported_status"`
	FailureCode          *string                     `json:"failure_code"`
	ReportedAt           time.Time                   `json:"reported_at"`
	Outcome              domain.ProviderEventOutcome `json:"outcome"`
	ReceivedAt           time.Time                   `json:"received_at"`
}

func ProviderEventsOf(rows []db.ProviderEvent) []ProviderEvent {
	events := make([]ProviderEvent, 0, len(rows))
	for _, row := range rows {
		events = append(events, ProviderEvent{
			EventID:              row.EventID,
			WithdrawalID:         row.WithdrawalID,
			ReportedWithdrawalID: row.ReportedWithdrawalID,
			ReportedStatus:       row.ReportedStatus,
			FailureCode:          row.FailureCode,
			ReportedAt:           row.ReportedAt,
			Outcome:              row.Outcome,
			ReceivedAt:           row.ReceivedAt,
		})
	}
	return events
}
