package documents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Backoff is the wait before vendor retry n: 30 s doubling, at most 15 minutes. A request keeps
// retrying while the vendor is down; the case shows "waiting on vendor" meanwhile.
func Backoff(attempt int32) time.Duration {
	wait := 30 * time.Second
	for i := int32(1); i < attempt && wait < 15*time.Minute; i++ {
		wait *= 2
	}
	return min(wait, 15*time.Minute)
}

// ReminderEvery is how often a reminder is drafted while documents are outstanding.
func ReminderEvery(deadlineDays int32) time.Duration {
	if deadlineDays >= 4 {
		return 48 * time.Hour
	}
	return 24 * time.Hour
}

// Synced counts what one pass did.
type Synced struct {
	Created, Unreachable, Received, Reminders, Expired int
}

// Sync is one pass of the document worker: create requests at the vendor, collect results,
// draft reminders, and expire requests past their deadline. Calls to the vendor happen outside
// any transaction; each answer is recorded in its own.
func Sync(ctx context.Context, pool *pgxpool.Pool, vendor KYCVendor, now time.Time) (Synced, error) {
	var out Synced
	if err := create(ctx, pool, vendor, now, &out); err != nil {
		return out, err
	}
	if err := collect(ctx, pool, vendor, now, &out); err != nil {
		return out, err
	}
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		if err := remind(ctx, q, now, &out); err != nil {
			return err
		}
		return expire(ctx, q, now, &out)
	})
	return out, err
}

func create(ctx context.Context, pool *pgxpool.Pool, vendor KYCVendor, now time.Time, out *Synced) error {
	var due []db.DocumentRequest
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		due, err = q.DueVendorCreations(ctx, now)
		return err
	})
	if err != nil {
		return err
	}
	for _, r := range due {
		items, err := listItems(ctx, pool, r.ID)
		if err != nil {
			return err
		}
		kinds := make([]string, 0, len(items))
		for _, item := range items {
			kinds = append(kinds, item.Kind)
		}
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		vendorID, callErr := vendor.CreateRequest(call, VendorRequest{
			IdempotencyKey: r.IdempotencyKey, CustomerID: r.CustomerID, Kinds: kinds,
			Deadline: now.Add(time.Duration(r.DeadlineDays) * 24 * time.Hour),
		})
		cancel()
		err = store.InTx(ctx, pool, func(q *db.Queries) error {
			current, err := q.GetDocumentRequestForUpdate(ctx, r.ID)
			if err != nil || current.VendorRequestID != nil {
				return err // Created meanwhile by another pass.
			}
			if callErr != nil {
				out.Unreachable++
				return unreachable(ctx, q, current, callErr, now, now.Add(Backoff(current.VendorAttempts+1)))
			}
			out.Created++
			deadline := now.Add(time.Duration(r.DeadlineDays) * 24 * time.Hour)
			err = q.RecordVendorCreated(ctx, db.RecordVendorCreatedParams{
				ID: r.ID, VendorRequestID: &vendorID, Deadline: pgtype.Timestamptz{Time: deadline, Valid: true},
				NextReminderAt: reminderAt(now, r.DeadlineDays, deadline),
			})
			if err != nil {
				return err
			}
			details := map[string]any{"vendor": vendor.Name(), "vendor_request_id": vendorID, "deadline": deadline, "attempt": current.VendorAttempts + 1}
			if current.VendorDownSince.Valid {
				details["waited_on_vendor_since"] = current.VendorDownSince.Time
			}
			return lifecycle.Record(ctx, q, r.ID, Worker, domain.ActionVendorRequestCreated, details)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// unreachable records a failed vendor call. The first failure in a run is audited; repeats only
// update the count, so a long outage is one entry with its start time.
func unreachable(ctx context.Context, q *db.Queries, r db.DocumentRequest, callErr error, now, next time.Time) error {
	message := callErr.Error()
	if len(message) > 500 {
		message = message[:500]
	}
	err := q.RecordVendorUnreachable(ctx, db.RecordVendorUnreachableParams{ID: r.ID, NextAttemptAt: next, VendorError: &message, Now: pgtype.Timestamptz{Time: now, Valid: true}})
	if err != nil || r.VendorState == "unreachable" {
		return err
	}
	return lifecycle.Record(ctx, q, r.ID, Worker, domain.ActionVendorUnreachable, map[string]any{"error": message})
}

func collect(ctx context.Context, pool *pgxpool.Pool, vendor KYCVendor, now time.Time, out *Synced) error {
	var waiting []db.DocumentRequest
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		waiting, err = q.RequestsAwaitingResults(ctx)
		return err
	})
	if err != nil {
		return err
	}
	for _, r := range waiting {
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		results, callErr := vendor.Results(call, *r.VendorRequestID)
		cancel()
		err := store.InTx(ctx, pool, func(q *db.Queries) error {
			current, err := q.GetDocumentRequestForUpdate(ctx, r.ID)
			if err != nil {
				return err
			}
			if callErr != nil {
				out.Unreachable++
				return unreachable(ctx, q, current, callErr, now, current.NextVendorAttemptAt)
			}
			if current.VendorState == "unreachable" {
				if err := reachable(ctx, q, current, now); err != nil {
					return err
				}
			}
			return receive(ctx, q, r.ID, results, now, out)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// reachable records the vendor answering again. The deadline moves by the time it was down, so
// the customer never loses days to our vendor's outage; the move is audited.
func reachable(ctx context.Context, q *db.Queries, r db.DocumentRequest, now time.Time) error {
	deadline, next := r.Deadline, r.NextReminderAt
	details := map[string]any{}
	if r.VendorDownSince.Valid && r.Deadline.Valid {
		down := now.Sub(r.VendorDownSince.Time)
		deadline = pgtype.Timestamptz{Time: r.Deadline.Time.Add(down), Valid: true}
		next = reminderAt(now, r.DeadlineDays, deadline.Time)
		details["down_since"], details["down_for"], details["deadline_moved_to"] = r.VendorDownSince.Time, down.Round(time.Second).String(), deadline.Time
	}
	if err := q.RecordVendorReachable(ctx, db.RecordVendorReachableParams{ID: r.ID, Deadline: deadline, NextReminderAt: next}); err != nil {
		return err
	}
	return lifecycle.Record(ctx, q, r.ID, Worker, domain.ActionVendorReachable, details)
}

func receive(ctx context.Context, q *db.Queries, requestID uuid.UUID, results []VendorResult, now time.Time, out *Synced) error {
	items, err := q.ListDocumentItems(ctx, requestID)
	if err != nil {
		return err
	}
	byKind := map[string]VendorResult{}
	for _, res := range results {
		byKind[res.Kind] = res // The latest upload of a kind wins: results come oldest first.
	}
	for _, item := range items {
		res, ok := byKind[item.Kind]
		if !ok || item.State != "requested" {
			continue
		}
		findings, _ := json.Marshal(res.Findings) // Yes/no per check: nothing from the document itself.
		err := q.ReceiveDocumentItem(ctx, db.ReceiveDocumentItemParams{
			ID: item.ID, VendorDocumentRef: &res.DocumentRef, VendorResult: &res.Result, VendorFindings: findings,
			ReceivedVia: ptr("vendor"), ReceivedAt: pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}
		out.Received++
		err = lifecycle.Record(ctx, q, requestID, Worker, domain.ActionDocumentReceived, map[string]any{
			"item_id": item.ID, "kind": item.Kind, "document_ref": res.DocumentRef, "vendor_result": res.Result,
		})
		if err != nil {
			return err
		}
	}
	c, err := q.GetCaseForUpdate(ctx, requestID)
	if err != nil {
		return err
	}
	return receivedIfComplete(ctx, q, &c, Worker, now)
}

func remind(ctx context.Context, q *db.Queries, now time.Time, out *Synced) error {
	due, err := q.DueReminders(ctx, pgtype.Timestamptz{Time: now, Valid: true})
	if err != nil {
		return err
	}
	for _, r := range due {
		items, err := q.ListDocumentItems(ctx, r.ID)
		if err != nil {
			return err
		}
		var outstanding []string
		for _, item := range items {
			if item.State == "requested" {
				outstanding = append(outstanding, item.Kind)
			}
		}
		e := Env{Q: q, Now: now, Actor: Worker}
		values := map[string]string{"documents": bulleted(outstanding), "deadline_date": r.Deadline.Time.Format("2 January 2006")}
		if _, err := e.draft(ctx, r.ID, r.CustomerID, "reminder", "document_reminder", values); err != nil {
			return err
		}
		if err := q.RecordReminderDrafted(ctx, db.RecordReminderDraftedParams{ID: r.ID, NextReminderAt: reminderAt(now, r.DeadlineDays, r.Deadline.Time)}); err != nil {
			return err
		}
		out.Reminders++
	}
	return nil
}

// expire closes a request past its deadline as expired, never as fine, and opens a task for the
// risk lead. While the vendor is unreachable nothing expires: we can't know what was uploaded.
func expire(ctx context.Context, q *db.Queries, now time.Time, out *Synced) error {
	due, err := q.DueExpiries(ctx, pgtype.Timestamptz{Time: now, Valid: true})
	if err != nil {
		return err
	}
	for _, r := range due {
		c, err := q.GetCaseForUpdate(ctx, r.ID)
		if err != nil {
			return err
		}
		items, err := q.ListDocumentItems(ctx, r.ID)
		if err != nil {
			return err
		}
		var missing []string
		for _, item := range items {
			if item.State == "requested" {
				missing = append(missing, kindWords[item.Kind])
			}
		}
		why := fmt.Sprintf("The deadline, %s, passed without: %s.", r.Deadline.Time.UTC().Format("2 January 2006 at 15:04 UTC"), strings.Join(missing, ", "))
		if err := lifecycle.MoveCase(ctx, q, &c, "expired", nil, domain.ActionExpired, map[string]any{"why": why, "missing": missing}, Worker, now); err != nil {
			return err
		}
		task := uuid.New()
		if err := q.InsertCase(ctx, db.InsertCaseParams{ID: task, CaseType: "document_overdue", CustomerID: &r.CustomerID, Status: "open", CreatedBy: Worker.ID, OpenedAt: now}); err != nil {
			return err
		}
		if err := q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: task, LinkedCaseID: r.ID, Reason: "overdue_of"}); err != nil {
			return err
		}
		if err := q.RecordOverdueCase(ctx, db.RecordOverdueCaseParams{ID: r.ID, OverdueCaseID: &task}); err != nil {
			return err
		}
		if err := lifecycle.Record(ctx, q, task, Worker, domain.ActionOpened, map[string]any{"why": why, "request_id": r.ID}); err != nil {
			return err
		}
		out.Expired++
	}
	return nil
}

func reminderAt(now time.Time, days int32, deadline time.Time) pgtype.Timestamptz {
	next := now.Add(ReminderEvery(days))
	if !next.Before(deadline) {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: next, Valid: true}
}

func listItems(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) ([]db.DocumentItem, error) {
	var items []db.DocumentItem
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		items, err = q.ListDocumentItems(ctx, id)
		return err
	})
	return items, err
}

// Runner is the document worker's nudge: the worker group in cmd/api runs Sync on a timer and
// at once when a new request kicks it.
type Runner struct {
	Pool   *pgxpool.Pool
	Vendor KYCVendor
	kick   chan struct{}
}

func NewRunner(pool *pgxpool.Pool, vendor KYCVendor) *Runner {
	return &Runner{Pool: pool, Vendor: vendor, kick: make(chan struct{}, 1)}
}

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
