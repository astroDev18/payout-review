// Package provider takes in payment-provider callbacks. It is the only way a withdrawal
// becomes paid: we record "paid" when the provider confirms it, never when a request is sent.
package provider

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
	"payoutreview/internal/views"
)

const SignatureHeader = "X-Provider-Signature"

// Sign is the HMAC-SHA256 of the raw body, hex-encoded, as the provider computes it.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func Verify(secret, body []byte, signature string) bool {
	return hmac.Equal([]byte(signature), []byte(Sign(secret, body)))
}

// Event is a callback body. Status is free text on purpose: an unknown status is recorded and
// refused, never rejected unseen.
type Event struct {
	EventID      string    `json:"event_id"`
	WithdrawalID string    `json:"withdrawal_id"`
	Status       string    `json:"status"`
	FailureCode  *string   `json:"failure_code"`
	OccurredAt   time.Time `json:"occurred_at"`
	// Set by the processor adapter that carried it: which processor, and the word it actually
	// sent, when Status is that word's meaning here.
	Adapter   string `json:"-"`
	RawStatus string `json:"-"`
}

func (e Event) Problems() []domain.Problem {
	var problems []domain.Problem
	required := []struct{ field, value string }{
		{"event_id", e.EventID}, {"withdrawal_id", e.WithdrawalID}, {"status", e.Status},
	}
	for _, r := range required {
		if r.value == "" || len(r.value) > 128 {
			problems = append(
				problems,
				domain.Problem{
					Field:   r.field,
					Code:    "invalid_field",
					Message: "Required, at most 128 characters.",
				},
			)
		}
	}
	if e.OccurredAt.IsZero() {
		problems = append(
			problems,
			domain.Problem{Field: "occurred_at", Code: "invalid_field", Message: "Required, RFC 3339."},
		)
	}
	return problems
}

type Ack struct {
	EventID   string                      `json:"event_id"`
	Outcome   domain.ProviderEventOutcome `json:"outcome"`
	Duplicate bool                        `json:"duplicate"`
}

// The status each provider report moves a withdrawal to, and the audit action it records.
var reportedMoves = map[string]struct {
	to     domain.WithdrawalStatus
	action domain.AuditAction
}{
	"received": {domain.StatusSubmitted, domain.ActionProviderAcknowledged},
	"paid":     {domain.StatusPaid, domain.ActionProviderConfirmedPaid},
	"failed":   {domain.StatusFailed, domain.ActionProviderFailed},
}

// Receive applies one authentic callback exactly once. Retries of the same event_id return the
// first outcome and change nothing, so a callback can never pay twice.
func Receive(
	ctx context.Context,
	q *db.Queries,
	event Event,
	bodyHash string,
	traceID uuid.UUID,
	now time.Time,
) (Ack, error) {
	if problems := event.Problems(); len(problems) > 0 {
		return Ack{}, domain.Invalid(problems...)
	}
	// Locking the withdrawal first serializes concurrent callbacks for it, so the duplicate
	// check below sees any event a racing call already committed.
	withdrawal, err := lockWithdrawal(ctx, q, event.WithdrawalID)
	if err != nil {
		return Ack{}, err
	}
	if earlier, err := store.Optional(q.GetProviderEvent(ctx, event.EventID)); err != nil || earlier != nil {
		return duplicate(earlier, bodyHash, err)
	}

	actor := lifecycle.Actor{ID: domain.ActorPaymentProvider, TraceID: traceID}
	outcome, err := apply(ctx, q, withdrawal, event, actor, now)
	if err != nil {
		return Ack{}, err
	}

	rawStatus := cmp.Or(event.RawStatus, event.Status)
	var withdrawalID *uuid.UUID
	if withdrawal != nil {
		withdrawalID = &withdrawal.ID
	}
	inserted, err := store.Optional(q.InsertProviderEvent(ctx, db.InsertProviderEventParams{
		EventID:              event.EventID,
		WithdrawalID:         withdrawalID,
		ReportedWithdrawalID: event.WithdrawalID,
		ReportedStatus:       event.Status,
		FailureCode:          event.FailureCode,
		ReportedAt:           event.OccurredAt,
		BodyHash:             bodyHash,
		Outcome:              outcome,
		Adapter:              cmp.Or(event.Adapter, domain.ProcessorGeneric),
		RawStatus:            &rawStatus,
	}))
	if err != nil {
		return Ack{}, fmt.Errorf("store provider event: %w", err)
	}
	if inserted == nil {
		// Only reachable for an unknown withdrawal, where no lock serialized the race; nothing was applied.
		earlier, err := store.Optional(q.GetProviderEvent(ctx, event.EventID))
		return duplicate(earlier, bodyHash, err)
	}
	return Ack{EventID: event.EventID, Outcome: outcome}, nil
}

func apply(
	ctx context.Context,
	q *db.Queries,
	w *db.WithdrawalCase,
	event Event,
	actor lifecycle.Actor,
	now time.Time,
) (domain.ProviderEventOutcome, error) {
	if w == nil {
		return domain.ProviderRefusedUnknownWithdrawal, nil
	}
	details := map[string]any{
		"event_id":        event.EventID,
		"reported_status": event.Status,
		"failure_code":    event.FailureCode,
	}
	move, known := reportedMoves[event.Status]
	if !known {
		return domain.ProviderRefusedUnknownStatus, lifecycle.Record(
			ctx,
			q,
			w.ID,
			actor,
			domain.ActionProviderEventRefused,
			details,
		)
	}
	if w.Status == move.to || isLateAcknowledgement(w.Status, move.to) {
		return domain.ProviderNoChange, nil
	}
	allowed, err := lifecycle.CanMove(ctx, q, "withdrawal", string(w.Status), string(move.to))
	if err != nil {
		return "", err
	}
	if !allowed {
		// For example "paid" on a withdrawal we rejected: never applied, always surfaced.
		details["our_status"] = w.Status
		return domain.ProviderRefusedIllegalTransition, lifecycle.Record(
			ctx,
			q,
			w.ID,
			actor,
			domain.ActionProviderEventRefused,
			details,
		)
	}
	err = lifecycle.Move(ctx, q, w, lifecycle.Change{
		To: move.to, ReviewerID: w.ReviewerID, Action: move.action, Details: details,
	}, actor, now)
	return domain.ProviderApplied, err
}

// isLateAcknowledgement is a "received" arriving after the final paid or failed report:
// out of order, harmless, and not a mismatch.
func isLateAcknowledgement(current, reported domain.WithdrawalStatus) bool {
	return reported == domain.StatusSubmitted &&
		(current == domain.StatusPaid || current == domain.StatusFailed)
}

func lockWithdrawal(ctx context.Context, q *db.Queries, reported string) (*db.WithdrawalCase, error) {
	id, err := uuid.Parse(reported)
	if err != nil {
		return nil, nil // Not one of our IDs: recorded as an unknown withdrawal.
	}
	withdrawal, err := store.Optional(views.LockWithdrawal(ctx, q, id))
	if err != nil {
		return nil, fmt.Errorf("lock withdrawal %s: %w", id, err)
	}
	return withdrawal, nil // nil when it is not ours: recorded as an unknown withdrawal.
}

func duplicate(earlier *db.ProviderEvent, bodyHash string, err error) (Ack, error) {
	if err != nil {
		return Ack{}, err
	}
	if earlier.BodyHash != bodyHash {
		return Ack{}, domain.Conflict(domain.Problem{
			Field: "event_id", Code: "event_id_reused", Message: "This event_id was already sent with a different body.",
		})
	}
	return Ack{EventID: earlier.EventID, Outcome: earlier.Outcome, Duplicate: true}, nil
}
