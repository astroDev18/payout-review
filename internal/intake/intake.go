// Package intake takes a withdrawal in from the operator's platform, investigates it, and
// queues it for a human. Nothing is ever paid here.
package intake

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// MaxWithdrawalCents is $1M: anything larger is a typo or needs a different process.
const MaxWithdrawalCents = 1_000_000_00

type Request struct {
	ExternalReference string `json:"external_reference"`
	CustomerID        string `json:"customer_id"`
	PayoutMethodID    string `json:"payout_method_id"`
	AmountCents       int64  `json:"amount_cents"`
	Currency          string `json:"currency"`
	// When the customer asked, if earlier than now: the operator's own timestamp. Optional.
	CustomerRequestedAt *time.Time `json:"customer_requested_at,omitempty"`
	// Which processor will carry the payout: one of domain.Processors. Optional; "generic" when
	// left out. It lets a silent processor be grouped into one outage case.
	Processor string `json:"processor,omitempty"`
}

// maxCustomerWait bounds how far back an operator may date a request: older is a data error.
const maxCustomerWait = 30 * 24 * time.Hour

// Normalized trims identifiers, so " c-1" and "c-1" are one customer and hash the same.
func (r Request) Normalized() Request {
	r.ExternalReference = strings.TrimSpace(r.ExternalReference)
	r.CustomerID = strings.TrimSpace(r.CustomerID)
	r.PayoutMethodID = strings.TrimSpace(r.PayoutMethodID)
	return r
}

// Problems lists every format error at once, each naming the field to fix.
func (r Request) Problems(now time.Time) []domain.Problem {
	var problems []domain.Problem
	identifiers := []struct{ field, value string }{
		{"external_reference", r.ExternalReference},
		{"customer_id", r.CustomerID},
		{"payout_method_id", r.PayoutMethodID},
	}
	for _, id := range identifiers {
		if id.value == "" || len(id.value) > 64 {
			problems = append(problems, domain.Problem{
				Field: id.field, Code: "invalid_identifier", Message: "Required, at most 64 characters.",
			})
		}
	}
	if r.AmountCents <= 0 || r.AmountCents > MaxWithdrawalCents {
		problems = append(problems, domain.Problem{
			Field: "amount_cents", Code: "invalid_amount",
			Message: fmt.Sprintf("Whole cents, from 1 to %d.", MaxWithdrawalCents),
		})
	}
	if at := r.CustomerRequestedAt; at != nil && (at.After(now) || now.Sub(*at) > maxCustomerWait) {
		problems = append(problems, domain.Problem{
			Field: "customer_requested_at", Code: "invalid_customer_requested_at",
			Message: "When the customer asked: not in the future, and at most 30 days ago.",
		})
	}
	if r.Processor != "" && !slices.Contains(domain.Processors, r.Processor) {
		problems = append(problems, domain.Problem{
			Field: "processor", Code: "unknown_processor",
			Message: "One of: " + strings.Join(domain.Processors, ", ") + ".",
		})
	}
	if r.Currency != "USD" {
		problems = append(problems, domain.Problem{
			Field: "currency", Code: "unsupported_currency", Message: "Only USD is supported.",
		})
	}
	return problems
}

type Result struct {
	Withdrawal db.WithdrawalCase
	Created    bool // False when an identical retry returned the original.
}

type Submission struct {
	Actor          lifecycle.Actor
	Now            time.Time
	IdempotencyKey uuid.UUID
	Request        Request
	Policy         investigation.Policy
	Narrator       investigation.Narrator
}

func Submit(ctx context.Context, q *db.Queries, s Submission) (Result, error) {
	request := s.Request.Normalized()
	if problems := request.Problems(s.Now); len(problems) > 0 {
		return Result{}, domain.Invalid(problems...)
	}

	newID := uuid.New()
	earlierID, err := reserveKey(ctx, q, s.Actor.ID, s.IdempotencyKey, request, newID)
	if err != nil {
		return Result{}, err
	}
	if earlierID != nil {
		earlier, err := q.GetWithdrawal(ctx, *earlierID)
		return Result{Withdrawal: earlier, Created: false}, err
	}
	if err := checkReferences(ctx, q, request); err != nil {
		return Result{}, err
	}

	// The case carries the lifecycle; the withdrawal row carries what was asked for.
	err = q.InsertWithdrawalCase(ctx, db.InsertWithdrawalCaseParams{
		ID: newID, CustomerID: &request.CustomerID, CreatedBy: s.Actor.ID, OpenedAt: s.Now,
	})
	if err != nil {
		return Result{}, fmt.Errorf("insert withdrawal case: %w", err)
	}
	err = q.InsertWithdrawal(ctx, db.InsertWithdrawalParams{
		ID:                  newID,
		ExternalReference:   request.ExternalReference,
		CustomerID:          request.CustomerID,
		PayoutMethodID:      request.PayoutMethodID,
		AmountCents:         request.AmountCents,
		Currency:            request.Currency,
		CreatedBy:           s.Actor.ID,
		RequestedAt:         s.Now,
		CustomerRequestedAt: customerRequestedAt(request, s.Now),
		Processor:           cmp.Or(request.Processor, domain.ProcessorGeneric),
	})
	if err != nil {
		return Result{}, fmt.Errorf("insert withdrawal: %w", err)
	}
	withdrawal, err := q.GetWithdrawal(ctx, newID)
	if err != nil {
		return Result{}, err
	}
	err = lifecycle.Record(ctx, q, withdrawal.ID, s.Actor, domain.ActionReceived, map[string]any{
		"external_reference": request.ExternalReference,
		"amount_cents":       request.AmountCents,
		"payout_method_id":   request.PayoutMethodID,
	})
	if err != nil {
		return Result{}, err
	}

	recommendation, err := investigation.Record(ctx, q, withdrawal, s.Policy, s.Narrator)
	if err != nil {
		return Result{}, err
	}
	automated := lifecycle.Actor{ID: domain.ActorAutomatedReviewer, TraceID: s.Actor.TraceID}
	err = lifecycle.Move(ctx, q, &withdrawal, lifecycle.Change{
		To:     domain.StatusQueued,
		Action: domain.ActionInvestigated,
		Details: map[string]any{
			"recommendation_id": recommendation.ID,
			"recommendation":    recommendation.Outcome,
			"policy_version":    recommendation.PolicyVersion,
		},
	}, automated, s.Now)
	if err != nil {
		return Result{}, err
	}
	return Result{Withdrawal: withdrawal, Created: true}, nil
}

// reserveKey claims the idempotency key for a new withdrawal, or returns the withdrawal an
// earlier identical call made. A concurrent retry blocks on the insert until the first commits.
func reserveKey(
	ctx context.Context,
	q *db.Queries,
	callerID string,
	key uuid.UUID,
	request Request,
	newID uuid.UUID,
) (*uuid.UUID, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(digest[:])
	reserved, err := store.Optional(q.ReserveIdempotencyKey(ctx, db.ReserveIdempotencyKeyParams{
		CallerID: callerID, Key: key, BodyHash: bodyHash, WithdrawalID: newID,
	}))
	if err != nil {
		return nil, fmt.Errorf("reserve idempotency key: %w", err)
	}
	if reserved != nil {
		return nil, nil
	}
	earlier, err := q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{CallerID: callerID, Key: key})
	if err != nil {
		return nil, fmt.Errorf("load idempotency key: %w", err)
	}
	if earlier.BodyHash != bodyHash {
		return nil, domain.Conflict(domain.Problem{
			Field: "Idempotency-Key", Code: "idempotency_key_reused",
			Message: "This key was already used for a different withdrawal; send a new key.",
		})
	}
	return &earlier.WithdrawalID, nil
}

func checkReferences(ctx context.Context, q *db.Queries, r Request) error {
	var problems []domain.Problem
	customer, err := store.Optional(q.GetCustomer(ctx, r.CustomerID))
	if err != nil {
		return err
	}
	if customer == nil {
		problems = append(problems, domain.Problem{
			Field: "customer_id", Code: "unknown_customer", Message: "No customer " + r.CustomerID + ".",
		})
	}
	method, err := store.Optional(q.GetPaymentMethod(ctx, r.PayoutMethodID))
	if err != nil {
		return err
	}
	if method == nil {
		problems = append(problems, domain.Problem{
			Field: "payout_method_id", Code: "unknown_payout_method", Message: "No payment method " + r.PayoutMethodID + ".",
		})
	}
	if len(problems) > 0 {
		return domain.Invalid(problems...)
	}
	existing, err := store.Optional(q.GetWithdrawalByReference(ctx, r.ExternalReference))
	if err != nil {
		return err
	}
	if existing != nil {
		return domain.Conflict(domain.Problem{
			Field: "external_reference", Code: "duplicate_external_reference",
			Message: "A withdrawal with this external_reference already exists.",
		})
	}
	return nil
}

func customerRequestedAt(r Request, now time.Time) time.Time {
	if r.CustomerRequestedAt == nil {
		return now
	}
	return r.CustomerRequestedAt.UTC()
}
