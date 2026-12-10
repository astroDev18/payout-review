// Package tracking answers "where's my withdrawal?" for support, the operator's platform and
// the customer, without any internal risk reasoning.
package tracking

import (
	"context"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
	"payoutreview/internal/views"
)

type Step struct {
	Action    domain.AuditAction `json:"action"`
	At        time.Time          `json:"at"`
	ActorRole domain.Role        `json:"actor_role"`
}

// Tracking is what happened and when. It has no field for reasons, notes or evidence, so
// none can leak by accident.
type Tracking struct {
	ID                uuid.UUID               `json:"id"`
	ExternalReference string                  `json:"external_reference"`
	CustomerID        string                  `json:"customer_id"`
	AmountCents       int64                   `json:"amount_cents"`
	Currency          string                  `json:"currency"`
	Status            domain.WithdrawalStatus `json:"status"`
	RequestedAt       time.Time               `json:"requested_at"`
	CustomerRequested time.Time               `json:"customer_requested_at"`
	Steps             []Step                  `json:"steps"`
	PaymentIssues     []string                `json:"payment_issues"`
}

func Track(ctx context.Context, q *db.Queries, id uuid.UUID) (Tracking, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, q, id, false)
	if err != nil {
		return Tracking{}, err
	}
	return build(ctx, q, withdrawal)
}

func TrackByReference(ctx context.Context, q *db.Queries, reference string) ([]Tracking, error) {
	withdrawal, err := store.Optional(q.GetWithdrawalByReference(ctx, reference))
	if err != nil || withdrawal == nil {
		return []Tracking{}, err
	}
	tracking, err := build(ctx, q, *withdrawal)
	return []Tracking{tracking}, err
}

func TrackCustomer(
	ctx context.Context,
	q *db.Queries,
	customerID string,
	limit, offset int32,
) ([]Tracking, error) {
	withdrawals, err := q.ListCustomerWithdrawals(ctx, db.ListCustomerWithdrawalsParams{
		CustomerID: customerID, Limit: limit, Offset: offset,
	})
	if err != nil {
		return nil, err
	}
	results := make([]Tracking, 0, len(withdrawals))
	for _, withdrawal := range withdrawals {
		tracking, err := build(ctx, q, withdrawal)
		if err != nil {
			return nil, err
		}
		results = append(results, tracking)
	}
	return results, nil
}

func build(ctx context.Context, q *db.Queries, w db.WithdrawalCase) (Tracking, error) {
	// ListSteps selects action, time and role only; audit details never leave the database here.
	rows, err := q.ListSteps(ctx, w.ID)
	if err != nil {
		return Tracking{}, err
	}
	steps := make([]Step, 0, len(rows))
	for _, row := range rows {
		steps = append(steps, Step{Action: row.Action, At: row.OccurredAt, ActorRole: row.ActorRole})
	}
	issues, err := q.OpenFindingMessages(ctx, w.ID)
	if err != nil {
		return Tracking{}, err
	}
	if issues == nil {
		issues = []string{}
	}
	return Tracking{
		ID:                w.ID,
		ExternalReference: w.ExternalReference,
		CustomerID:        w.CustomerID,
		AmountCents:       w.AmountCents,
		Currency:          w.Currency,
		Status:            w.Status,
		RequestedAt:       w.RequestedAt,
		CustomerRequested: w.CustomerRequestedAt,
		Steps:             steps,
		PaymentIssues:     issues,
	}, nil
}

type CustomerStatus string

const (
	CustomerInReview   CustomerStatus = "in_review"
	CustomerProcessing CustomerStatus = "processing"
	CustomerPaid       CustomerStatus = "paid"
	CustomerDeclined   CustomerStatus = "declined"
	CustomerFailed     CustomerStatus = "failed"
)

// customerStatuses is deliberately coarse: a hold reads as "in review", so no internal signal
// reaches the customer.
var customerStatuses = map[domain.WithdrawalStatus]CustomerStatus{
	domain.StatusReceived:  CustomerInReview,
	domain.StatusQueued:    CustomerInReview,
	domain.StatusClaimed:   CustomerInReview,
	domain.StatusOnHold:    CustomerInReview,
	domain.StatusApproved:  CustomerProcessing,
	domain.StatusSubmitted: CustomerProcessing,
	domain.StatusPaid:      CustomerPaid,
	domain.StatusRejected:  CustomerDeclined,
	domain.StatusFailed:    CustomerFailed,
}

type CustomerView struct {
	ID          uuid.UUID      `json:"id"`
	AmountCents int64          `json:"amount_cents"`
	Currency    string         `json:"currency"`
	RequestedAt time.Time      `json:"requested_at"`
	Status      CustomerStatus `json:"status"`
}

func CustomerViewOf(w db.WithdrawalCase) CustomerView {
	status, known := customerStatuses[w.Status]
	if !known {
		status = CustomerInReview // Never claim "paid" for a state we don't recognize.
	}
	return CustomerView{
		ID:          w.ID,
		AmountCents: w.AmountCents,
		Currency:    w.Currency,
		RequestedAt: w.RequestedAt,
		Status:      status,
	}
}

func CustomerWithdrawals(
	ctx context.Context,
	q *db.Queries,
	customerID string,
	limit, offset int32,
) ([]CustomerView, error) {
	withdrawals, err := q.ListCustomerWithdrawals(ctx, db.ListCustomerWithdrawalsParams{
		CustomerID: customerID, Limit: limit, Offset: offset,
	})
	if err != nil {
		return nil, err
	}
	out := make([]CustomerView, 0, len(withdrawals))
	for _, withdrawal := range withdrawals {
		out = append(out, CustomerViewOf(withdrawal))
	}
	return out, nil
}

// CustomerWithdrawal returns one of the customer's own withdrawals; anyone else's is a 404.
func CustomerWithdrawal(
	ctx context.Context,
	q *db.Queries,
	customerID string,
	id uuid.UUID,
) (CustomerView, error) {
	withdrawal, err := views.LoadWithdrawal(ctx, q, id, false)
	if err != nil {
		return CustomerView{}, err
	}
	if withdrawal.CustomerID != customerID {
		return CustomerView{}, views.NotFound(id)
	}
	return CustomerViewOf(withdrawal), nil
}
