package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// MaxAttempts: after this many failed calls the write-back stops and becomes a case for ops.
const MaxAttempts = 5

// Worker is the actor that records write-back results.
var Worker = lifecycle.Actor{ID: "account-actions"}

// Backoff is the wait before retry n: 10 s doubling, at most 10 minutes.
func Backoff(attempt int32) time.Duration {
	wait := 10 * time.Second
	for i := int32(1); i < attempt && wait < 10*time.Minute; i++ {
		wait *= 2
	}
	return min(wait, 10*time.Minute)
}

// Delivered counts what one pass did.
type Delivered struct {
	Applied, Retrying, Failed int
}

// Deliver sends every due write-back once. The approval that created each one has already
// committed; the call to the operator happens outside any transaction, and its answer is
// recorded in a new one. Only the operator's confirmed answer marks an action applied.
func Deliver(ctx context.Context, pool *pgxpool.Pool, admin OperatorAdmin, now time.Time) (Delivered, error) {
	var due []db.WriteBack
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		due, err = q.LeaseDueWriteBacks(ctx, db.LeaseDueWriteBacksParams{
			LeaseUntil: pgtype.Timestamptz{Time: now.Add(2 * time.Minute), Valid: true}, Now: now, MaxRows: 20,
		})
		return err
	})
	if err != nil {
		return Delivered{}, err
	}
	var out Delivered
	for _, wb := range due {
		var action db.AccountAction
		err := store.InTx(ctx, pool, func(q *db.Queries) error {
			row, err := q.GetAccountAction(ctx, wb.ActionID)
			action = row.AccountAction
			return err
		})
		if err != nil {
			return out, err
		}
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		applied, callErr := admin.Apply(call, Change{
			IdempotencyKey: wb.IdempotencyKey, ActionID: action.ID, CustomerID: action.CustomerID,
			Action: action.Action, Flag: derefOr(action.Flag, ""), Note: derefOr(action.Note, ""), BonusID: derefOr(action.BonusID, ""),
		})
		cancel()
		var result string
		err = store.InTx(ctx, pool, func(q *db.Queries) error {
			var err error
			result, err = record(ctx, q, action, applied, callErr, admin.Name(), now)
			return err
		})
		if err != nil {
			return out, err
		}
		switch result {
		case "applied", "already_in_state":
			out.Applied++
		case "pending":
			out.Retrying++
		default:
			out.Failed++
		}
	}
	return out, nil
}

// record stores one call's answer. A known answer settles it; an error is retried after its
// backoff, and after MaxAttempts becomes a "write-back failed" case. Nothing is assumed applied.
func record(ctx context.Context, q *db.Queries, action db.AccountAction, applied Applied, callErr error, adapter string, now time.Time) (string, error) {
	wb, err := q.GetWriteBackForUpdate(ctx, action.ID)
	if err != nil {
		return "", err
	}
	if wb.State != "pending" {
		return wb.State, nil // Settled by someone else meanwhile (a person confirmed it by hand).
	}
	attempts := wb.Attempts + 1
	params := db.RecordWriteBackResultParams{ActionID: wb.ActionID, Attempts: attempts, NextAttemptAt: wb.NextAttemptAt, FailedCaseID: wb.FailedCaseID}
	audit := map[string]any{"adapter": adapter, "attempt": attempts, "idempotency_key": wb.IdempotencyKey}
	if callErr == nil {
		params.Response, _ = json.Marshal(applied)
		audit["outcome"] = applied.Outcome
		audit["account"] = applied.Account
		switch applied.Outcome {
		case "applied", "already_in_state":
			params.State = applied.Outcome
			params.AppliedAt = pgtype.Timestamptz{Time: now, Valid: true}
			if err := q.RecordWriteBackResult(ctx, params); err != nil {
				return "", err
			}
			c, err := q.GetCaseForUpdate(ctx, action.ID)
			if err != nil {
				return "", err
			}
			return params.State, lifecycle.MoveCase(ctx, q, &c, "applied", c.AssigneeID, domain.ActionWriteBackApplied, audit, Worker, now)
		case "customer_closed":
			params.State = "customer_closed"
			return params.State, failed(ctx, q, action, params, audit, "The customer's account is closed in the operator's admin; the action can't be applied.", now)
		}
		callErr = fmt.Errorf("unknown outcome %q from %s", applied.Outcome, adapter)
	}
	message := callErr.Error()
	if len(message) > 500 {
		message = message[:500]
	}
	params.LastError = &message
	audit["error"] = message
	if attempts >= MaxAttempts {
		params.State = "failed"
		return params.State, failed(ctx, q, action, params, audit,
			fmt.Sprintf("The operator's admin didn't confirm after %d attempts: %s", attempts, message), now)
	}
	params.State = "pending"
	params.NextAttemptAt = now.Add(Backoff(attempts))
	if err := q.RecordWriteBackResult(ctx, params); err != nil {
		return "", err
	}
	return params.State, lifecycle.Record(ctx, q, action.ID, Worker, domain.ActionWriteBackAttempted, audit)
}

// failed stops a write-back and opens a case for ops. The approval stays recorded; the action
// stays "approved", shown as not yet applied.
func failed(ctx context.Context, q *db.Queries, action db.AccountAction, params db.RecordWriteBackResultParams,
	audit map[string]any, why string, now time.Time) error {
	id := uuid.New()
	err := q.InsertCase(ctx, db.InsertCaseParams{
		ID: id, CaseType: "write_back_failed", CustomerID: &action.CustomerID, Status: "open", CreatedBy: Worker.ID, OpenedAt: now,
	})
	if err != nil {
		return err
	}
	params.FailedCaseID = &id
	if err := q.RecordWriteBackResult(ctx, params); err != nil {
		return err
	}
	if err := q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: id, LinkedCaseID: action.ID, Reason: "write_back_of"}); err != nil {
		return err
	}
	audit["why"] = why
	audit["failed_case_id"] = id
	if err := lifecycle.Record(ctx, q, id, Worker, domain.ActionOpened, audit); err != nil {
		return err
	}
	return lifecycle.Record(ctx, q, action.ID, Worker, domain.ActionWriteBackFailed, audit)
}

// Fix is how ops closes a "write-back failed" case.
type Fix struct {
	Outcome string `json:"outcome"` // retry, applied_by_hand, dismissed
	Note    string `json:"note"`
}

var FixOutcomes = []string{"retry", "applied_by_hand", "dismissed"}

// ResolveFailure closes a failed write-back's case: send it again, record that a person applied
// it in the admin, or dismiss it (the action stays approved and not applied).
func (e Env) ResolveFailure(ctx context.Context, caseID uuid.UUID, f Fix) (db.Case, error) {
	c, err := store.Optional(e.Q.GetCaseForUpdate(ctx, caseID))
	if err != nil {
		return db.Case{}, err
	}
	if c == nil || c.CaseType != "write_back_failed" {
		return db.Case{}, cases.NotYours()
	}
	if e.Role != domain.RoleOpsAdmin {
		return db.Case{}, domain.Forbidden(domain.Problem{Field: "role", Code: "ops_only", Message: "Ops resolves failed write-backs."})
	}
	if c.Status != "triaging" || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_resolve", Message: "Claim the case first."})
	}
	note := strings.TrimSpace(f.Note)
	if note == "" || len(note) > 2000 {
		return db.Case{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say what you did, in up to 2,000 characters."})
	}
	links, err := e.Q.LinkedCaseIDs(ctx, caseID)
	if err != nil || len(links) == 0 {
		return db.Case{}, errors.Join(err, fmt.Errorf("failed write-back case %s has no action", caseID))
	}
	actionID := links[0]
	wb, err := e.Q.GetWriteBackForUpdate(ctx, actionID)
	if err != nil {
		return db.Case{}, err
	}
	to := "resolved"
	switch f.Outcome {
	case "retry":
		if wb.State != "failed" {
			return db.Case{}, domain.Conflict(domain.Problem{Field: "outcome", Code: "cannot_retry", Message: "Only a write-back that ran out of attempts is retried; a closed account stays closed."})
		}
		err = e.Q.RecordWriteBackResult(ctx, db.RecordWriteBackResultParams{
			ActionID: actionID, State: "pending", Attempts: 0, NextAttemptAt: e.Now, LastError: wb.LastError, FailedCaseID: wb.FailedCaseID,
		})
	case "applied_by_hand":
		err = e.confirm(ctx, actionID, note)
	case "dismissed":
		to = "dismissed"
	default:
		return db.Case{}, domain.Invalid(domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "retry, applied_by_hand or dismissed."})
	}
	if err != nil {
		return db.Case{}, err
	}
	_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: caseID, Outcome: to, ReasonCode: &f.Outcome, Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	})
	if err != nil {
		return db.Case{}, err
	}
	action := domain.ActionResolved
	if to == "dismissed" {
		action = domain.ActionDismissed
	}
	err = lifecycle.MoveCase(ctx, e.Q, c, to, c.AssigneeID, action, map[string]any{"fix": f.Outcome, "note": note, "action_id": actionID}, e.Actor, e.Now)
	return *c, err
}

// ConfirmManually records that a person applied an approved action in the operator's admin:
// manual mode, or after a failed write-back. The person is named; nothing is assumed.
func (e Env) ConfirmManually(ctx context.Context, actionID uuid.UUID, note string) error {
	if e.Role != domain.RoleOpsAdmin {
		return domain.Forbidden(domain.Problem{Field: "role", Code: "ops_only", Message: "Ops confirms an action applied by hand."})
	}
	note = strings.TrimSpace(note)
	if note == "" || len(note) > 2000 {
		return domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say where and how you applied it."})
	}
	wb, err := store.Optional(e.Q.GetWriteBackForUpdate(ctx, actionID))
	if err != nil {
		return err
	}
	if wb == nil || wb.State != "awaiting_person" {
		return domain.Conflict(domain.Problem{Field: "id", Code: "not_awaiting_person", Message: "Only an action waiting for a person is confirmed by hand."})
	}
	return e.confirm(ctx, actionID, note)
}

func (e Env) confirm(ctx context.Context, actionID uuid.UUID, note string) error {
	err := e.Q.ConfirmWriteBackManually(ctx, db.ConfirmWriteBackManuallyParams{
		ActionID: actionID, State: "applied", AppliedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}, ConfirmedBy: &e.Actor.ID,
	})
	if err != nil {
		return err
	}
	c, err := e.Q.GetCaseForUpdate(ctx, actionID)
	if err != nil {
		return err
	}
	return lifecycle.MoveCase(ctx, e.Q, &c, "applied", c.AssigneeID, domain.ActionWriteBackConfirmedByHand, map[string]any{"note": note}, e.Actor, e.Now)
}

// Runner delivers write-backs every few seconds, and at once when nudged after an approval.
type Runner struct {
	Pool  *pgxpool.Pool
	Admin OperatorAdmin
	kick  chan struct{}
}

func NewRunner(pool *pgxpool.Pool, admin OperatorAdmin) *Runner {
	return &Runner{Pool: pool, Admin: admin, kick: make(chan struct{}, 1)}
}

// Kick asks for a pass now. Never blocks: a pass already asked for covers this one.
func (r *Runner) Kick() {
	if r == nil {
		return
	}
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Kicked is the channel a nudge arrives on, for the worker group.
func (r *Runner) Kicked() <-chan struct{} {
	if r == nil {
		return nil
	}
	return r.kick
}
