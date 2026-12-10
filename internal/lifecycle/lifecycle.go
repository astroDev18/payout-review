// Package lifecycle moves cases through their state machines. Move is the only code that writes
// a case's status, and it records the move in the same transaction.
//
// The state machines are data (case_transitions, migration 00003): Move looks the move up there
// to refuse it with a clear message, and the case_lifecycle trigger refuses it again if code
// ever skips this. The withdrawal graph:
//
//	received -> queued -> claimed -> approved -> submitted -> paid
//	                       |   ^  \       \            \
//	                       v   |   rejected  `-> failed  `-> failed
//	                      on_hold
package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// Actor is who is acting, and the trace ID of the call or job they are acting in.
type Actor struct {
	ID      string
	TraceID uuid.UUID
}

type Change struct {
	To         domain.WithdrawalStatus
	ReviewerID *string // The assignee after the move; pass the current one to keep it.
	Action     domain.AuditAction
	Details    map[string]any
}

// CanMove reports whether the case type's state machine has the move from -> to.
func CanMove(ctx context.Context, q *db.Queries, caseType, from, to string) (bool, error) {
	_, err := q.GetCaseTransition(ctx, db.GetCaseTransitionParams{CaseType: caseType, FromStatus: from, ToStatus: to})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// MoveCase changes a case's status and assignee and records it, or refuses a move its state
// machine doesn't have. It updates c in place so the caller sees the new state.
func MoveCase(ctx context.Context, q *db.Queries, c *db.Case, to string, assignee *string,
	action domain.AuditAction, details map[string]any, actor Actor, now time.Time) error {
	allowed, err := CanMove(ctx, q, c.CaseType, c.Status, to)
	if err != nil {
		return err
	}
	if !allowed {
		return domain.Conflict(domain.Problem{
			Field:   "status",
			Code:    "illegal_transition",
			Message: fmt.Sprintf("A %s %s case cannot become %s.", c.Status, c.CaseType, to),
		})
	}
	err = q.MoveCase(ctx, db.MoveCaseParams{ID: c.ID, Status: to, AssigneeID: assignee, StatusChangedAt: now})
	if err != nil {
		return fmt.Errorf("move case %s to %s: %w", c.ID, to, err)
	}
	recorded := map[string]any{"from": c.Status, "to": to}
	for key, value := range details {
		recorded[key] = value
	}
	c.Status, c.AssigneeID, c.StatusChangedAt = to, assignee, now
	return Record(ctx, q, c.ID, actor, action, recorded)
}

// Move is MoveCase for a withdrawal, keeping the withdrawal view w in step with its case.
func Move(ctx context.Context, q *db.Queries, w *db.WithdrawalCase, change Change, actor Actor, now time.Time) error {
	c := db.Case{ID: w.ID, CaseType: "withdrawal", Status: string(w.Status), AssigneeID: w.ReviewerID}
	err := MoveCase(ctx, q, &c, string(change.To), change.ReviewerID, change.Action, change.Details, actor, now)
	if err != nil {
		return err
	}
	w.Status, w.ReviewerID, w.StatusChangedAt = change.To, change.ReviewerID, now
	return nil
}

// Record writes one append-only audit event in the caller's transaction, so the change and its
// history commit or fail together.
func Record(
	ctx context.Context,
	q *db.Queries,
	caseID uuid.UUID,
	actor Actor,
	action domain.AuditAction,
	details map[string]any,
) error {
	if details == nil {
		details = map[string]any{}
	}
	payload, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit details: %w", err)
	}
	err = q.InsertAuditEvent(ctx, db.InsertAuditEventParams{
		CaseID: caseID, ActorID: actor.ID, Action: action, TraceID: actor.TraceID, Details: payload,
	})
	if err != nil {
		return fmt.Errorf("record %s on %s: %w", action, caseID, err)
	}
	return nil
}
