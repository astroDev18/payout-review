// Package cases is the shared desk over every case type: the unified queue, one case, and the
// claim move. Type-specific work (a withdrawal's checks and decision) stays in its own package.
package cases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
)

// Summary is one row of the unified queue. Withdrawal fields are empty for other case types.
type Summary struct {
	ID                uuid.UUID `json:"id"`
	CaseType          string    `json:"case_type"`
	CustomerID        *string   `json:"customer_id"` // Null for a processor case with no customer yet.
	Status            string    `json:"status"`
	AssigneeID        *string   `json:"assignee_id"`
	OpenedAt          time.Time `json:"opened_at"`
	StatusChangedAt   time.Time `json:"status_changed_at"`
	WaitingSince      time.Time `json:"waiting_since"` // When the customer asked, for a withdrawal.
	ExternalReference *string   `json:"external_reference"`
	AmountCents       *int64    `json:"amount_cents"`
	Recommendation    *string   `json:"recommendation"` // The latest one, if the type has checks.
	Headline          *string   `json:"headline"`       // The first reason the case didn't pass.
	BlocksApproval    bool      `json:"blocks_approval"`
	SARReasons        []string  `json:"sar_reasons"`
}

type Filter struct {
	CaseType   *string
	Status     *string
	AssigneeID *string
	CustomerID *string
	VisibleTo  *string     // A reviewer's ID: only unclaimed cases and their own.
	Open       *bool       // True: not in a final status; false: in one.
	Unclaimed  *bool       // True: no one owns it.
	IDs        []uuid.UUID // Only these cases, e.g. one cause's.
	After      *Cursor     // The last row of the previous page.
}

// Cursor is where a page ends: its last row's wait start and ID.
type Cursor struct {
	WaitingSince time.Time
	ID           uuid.UUID
}

// FinalStatuses are the statuses no person acts on any more, across every case type. Approved and
// submitted withdrawals wait only on the processor.
var FinalStatuses = []string{
	"approved", "rejected", "submitted", "paid", "failed", "resolved", "written_off", "actioned",
	"dismissed", "applied", "accepted", "expired", "decided", "matched", "auto_resolved",
	"reversed_by_processor", "withdrawn",
}

func List(ctx context.Context, q *db.Queries, f Filter, limit, offset int32) ([]Summary, error) {
	params := db.ListCaseSummariesParams{
		Limit: limit, Offset: offset, CaseType: f.CaseType, Status: f.Status,
		AssigneeID: f.AssigneeID, CustomerID: f.CustomerID, VisibleTo: f.VisibleTo,
		Open: f.Open, Unclaimed: f.Unclaimed, Ids: f.IDs, FinalStatuses: FinalStatuses,
	}
	if f.After != nil {
		params.AfterWaiting = pgtype.Timestamptz{Time: f.After.WaitingSince, Valid: true}
		params.AfterID = &f.After.ID
	}
	rows, err := q.ListCaseSummaries(ctx, params)
	if err != nil {
		return nil, err
	}
	summaries := make([]Summary, 0, len(rows))
	for _, row := range rows {
		summary, err := summaryOf(row)
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

func summaryOf(row db.ListCaseSummariesRow) (Summary, error) {
	c := row.Case
	s := Summary{
		ID: c.ID, CaseType: c.CaseType, CustomerID: c.CustomerID, Status: c.Status,
		AssigneeID: c.AssigneeID, OpenedAt: c.OpenedAt, StatusChangedAt: c.StatusChangedAt,
		WaitingSince: row.WaitingSince, ExternalReference: row.ExternalReference,
		AmountCents: row.AmountCents, SARReasons: row.SarReasons,
	}
	if row.Recommendation == "" {
		return s, nil
	}
	s.Recommendation = &row.Recommendation
	var checks []investigation.CheckResult
	if err := json.Unmarshal(row.Checks, &checks); err != nil {
		return Summary{}, fmt.Errorf("read checks of case %s: %w", c.ID, err)
	}
	for _, check := range checks {
		for _, reason := range check.Reasons {
			if s.Headline == nil {
				s.Headline = &reason.Message
			}
			s.BlocksApproval = s.BlocksApproval || !reason.Overridable
		}
	}
	return s, nil
}

// NotYours is how a reviewer is refused a colleague's case: as if it weren't there.
func NotYours() error {
	return domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No case with this ID."})
}

// Get loads one case's envelope, or a not-found that names the field.
func Get(ctx context.Context, q *db.Queries, id uuid.UUID) (db.Case, error) {
	c, err := q.GetCase(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Case{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No case with this ID."})
	}
	return c, err
}

// Claim gives a case to the reviewer by its type's one claim move, from unowned to owned.
// Withdrawals are claimed through review.Desk instead, which also re-runs their checks.
func Claim(ctx context.Context, q *db.Queries, id uuid.UUID, reviewer lifecycle.Actor, now time.Time) (db.Case, error) {
	c, err := q.GetCaseForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Case{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No case with this ID."})
	}
	if err != nil {
		return db.Case{}, err
	}
	move, err := q.ClaimTransition(ctx, db.ClaimTransitionParams{CaseType: c.CaseType, FromStatus: c.Status})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Case{}, domain.Conflict(domain.Problem{
			Field: "status", Code: "not_claimable",
			Message: fmt.Sprintf("A %s %s case can't be claimed.", c.Status, c.CaseType),
		})
	}
	if err != nil {
		return db.Case{}, err
	}
	err = lifecycle.MoveCase(ctx, q, &c, move.ToStatus, &reviewer.ID, domain.ActionClaimed, nil, reviewer, now)
	return c, err
}

// Case is a case's envelope as the API returns it.
type Case struct {
	ID              uuid.UUID `json:"id"`
	CaseType        string    `json:"case_type"`
	CustomerID      *string   `json:"customer_id"`
	Status          string    `json:"status"`
	AssigneeID      *string   `json:"assignee_id"`
	OpenedAt        time.Time `json:"opened_at"`
	StatusChangedAt time.Time `json:"status_changed_at"`
}

func View(c db.Case) Case {
	return Case{
		ID: c.ID, CaseType: c.CaseType, CustomerID: c.CustomerID, Status: c.Status,
		AssigneeID: c.AssigneeID, OpenedAt: c.OpenedAt, StatusChangedAt: c.StatusChangedAt,
	}
}
