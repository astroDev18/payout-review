package actions

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Summary is one action in the list.
type Summary struct {
	ID             uuid.UUID `json:"id"`
	Action         string    `json:"action"`
	Flag           *string   `json:"flag"`
	BonusID        *string   `json:"bonus_id"` // For void_promo.
	Category       string    `json:"category"`
	NamedApprover  bool      `json:"named_approver_required"`
	CustomerID     string    `json:"customer_id"`
	Status         string    `json:"status"`
	AssigneeID     *string   `json:"assignee_id"`
	ProposedBy     string    `json:"proposed_by"`
	ProposedAt     time.Time `json:"proposed_at"`
	Reason         string    `json:"reason"`
	WriteBack      *string   `json:"write_back_state"` // Null until approved.
	Applied        bool      `json:"applied"`          // Only the operator's confirmation (or a named person's) sets it.
	WriteBackError *string   `json:"write_back_error"`
}

var named = map[string]bool{"responsible_gaming": true, "sar": true, "withdrawals": true}

func summary(a db.AccountAction, c db.Case, state *string, lastError *string) Summary {
	return Summary{
		ID: a.ID, Action: a.Action, Flag: a.Flag, BonusID: a.BonusID, Category: a.Category, NamedApprover: named[a.Category],
		CustomerID: a.CustomerID, Status: c.Status, AssigneeID: c.AssigneeID, ProposedBy: a.ProposedBy,
		ProposedAt: a.ProposedAt, Reason: a.Reason, WriteBack: state, Applied: c.Status == "applied",
		WriteBackError: lastError,
	}
}

// List is the actions in the given statuses, newest first.
func List(ctx context.Context, q *db.Queries, statuses []string) ([]Summary, error) {
	rows, err := q.ListAccountActions(ctx, db.ListAccountActionsParams{Statuses: statuses, MaxRows: 500})
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(rows))
	for _, r := range rows {
		out = append(out, summary(r.AccountAction, r.Case, r.WriteBackState, r.WriteBackError))
	}
	return out, nil
}

// Detail is one action with everything its approver needs.
type Detail struct {
	Summary
	Note          *string            `json:"note"`
	ProposedFrom  *uuid.UUID         `json:"proposed_from"`
	Evidence      json.RawMessage    `json:"evidence"`
	EvidenceHash  string             `json:"evidence_hash"`
	WithdrawalIDs []uuid.UUID        `json:"withdrawal_ids"`
	ApproverRoles []string           `json:"approver_roles"`
	MayApprove    bool               `json:"may_approve"`
	WhyNot        string             `json:"why_not,omitempty"`
	OpenDocuments []uuid.UUID        `json:"open_document_cases"` // An unrestrict waits for these, or an override note.
	WriteBackInfo *WriteBackView     `json:"write_back"`
	Findings      []Finding          `json:"findings"`
	Resolution    *db.CaseResolution `json:"-"`
	DecidedBy     *string            `json:"decided_by"`
	DecisionNote  *string            `json:"decision_note"`
	DecidedAt     *time.Time         `json:"decided_at"`
}

type WriteBackView struct {
	Mode           string          `json:"mode"`
	State          string          `json:"state"`
	Attempts       int32           `json:"attempts"`
	NextAttemptAt  time.Time       `json:"next_attempt_at"`
	LastError      *string         `json:"last_error"`
	Response       json.RawMessage `json:"response"`
	AppliedAt      *time.Time      `json:"applied_at"`
	ConfirmedBy    *string         `json:"confirmed_by"`
	FailedCaseID   *uuid.UUID      `json:"failed_case_id"`
	IdempotencyKey uuid.UUID       `json:"idempotency_key"`
}

// Detailed loads one action, as the given person sees it.
func (e Env) Detailed(ctx context.Context, id uuid.UUID) (*Detail, error) {
	row, err := store.Optional(e.Q.GetAccountAction(ctx, id))
	if err != nil || row == nil {
		return nil, err
	}
	a, c := row.AccountAction, row.Case
	wb, err := store.Optional(e.Q.GetWriteBack(ctx, id))
	if err != nil {
		return nil, err
	}
	var state, lastError *string
	if wb != nil {
		state, lastError = &wb.State, wb.LastError
	}
	rule, err := e.Q.GetActionRule(ctx, a.Category)
	if err != nil {
		return nil, err
	}
	d := &Detail{
		Summary: summary(a, c, state, lastError), Note: a.Note, ProposedFrom: a.ProposedFrom,
		Evidence: a.Evidence, EvidenceHash: a.EvidenceHash, WithdrawalIDs: a.WithdrawalIds,
		ApproverRoles: rule.ApproverRoles, OpenDocuments: []uuid.UUID{}, Findings: []Finding{},
	}
	d.MayApprove, d.WhyNot, err = e.mayApprove(ctx, a)
	if err != nil {
		return nil, err
	}
	if a.Action == "unrestrict" {
		docs, err := e.Q.OpenDocumentCasesForCustomer(ctx, &a.CustomerID)
		if err != nil {
			return nil, err
		}
		for _, doc := range docs {
			d.OpenDocuments = append(d.OpenDocuments, doc.ID)
		}
	}
	if wb != nil {
		v := &WriteBackView{Mode: wb.Mode, State: wb.State, Attempts: wb.Attempts, NextAttemptAt: wb.NextAttemptAt,
			LastError: wb.LastError, Response: wb.Response, ConfirmedBy: wb.ConfirmedBy, FailedCaseID: wb.FailedCaseID,
			IdempotencyKey: wb.IdempotencyKey}
		if wb.AppliedAt.Valid {
			at := wb.AppliedAt.Time
			v.AppliedAt = &at
		}
		d.WriteBackInfo = v
	}
	findings, err := e.Q.AccountFindingsForCustomer(ctx, a.CustomerID)
	if err != nil {
		return nil, err
	}
	for _, f := range findings {
		if f.ActionID != nil && *f.ActionID == a.ID {
			d.Findings = append(d.Findings, FindingOf(f))
		}
	}
	resolution, err := store.Optional(e.Q.GetCaseResolution(ctx, id))
	if err != nil {
		return nil, err
	}
	if resolution != nil {
		d.DecidedBy, d.DecisionNote, d.DecidedAt = &resolution.ResolvedBy, &resolution.Note, &resolution.ResolvedAt
	}
	return d, nil
}

// Finding is one difference reconcile found between what we approved and the operator's admin.
type Finding struct {
	ID         int64      `json:"id"`
	CustomerID string     `json:"customer_id"`
	ActionID   *uuid.UUID `json:"action_id"`
	Field      string     `json:"field"`
	Expected   string     `json:"expected"`
	Actual     string     `json:"actual"`
	Message    string     `json:"message"`
	DetectedAt time.Time  `json:"detected_at"`
}

func FindingOf(f db.AccountFinding) Finding {
	return Finding{ID: f.ID, CustomerID: f.CustomerID, ActionID: f.ActionID, Field: f.Field, Expected: f.Expected,
		Actual: f.Actual, Message: f.Message, DetectedAt: f.DetectedAt}
}

// Findings is the newest findings first.
func Findings(ctx context.Context, q *db.Queries) ([]Finding, error) {
	rows, err := q.ListAccountFindings(ctx, 500)
	out := make([]Finding, 0, len(rows))
	for _, f := range rows {
		out = append(out, FindingOf(f))
	}
	return out, err
}

// WriteBackHealth is the write-back queue at a glance, for the actions page.
type WriteBackHealth struct {
	Pending        int64    `json:"pending"`
	AwaitingPerson int64    `json:"awaiting_person"`
	Failed         int64    `json:"failed"`
	Applied        int64    `json:"applied"`
	LagSeconds     *float64 `json:"lag_seconds"` // How long the oldest pending write-back has waited.
}

func Health(ctx context.Context, q *db.Queries, now time.Time) (WriteBackHealth, error) {
	h, err := q.WriteBackHealth(ctx)
	if err != nil {
		return WriteBackHealth{}, err
	}
	out := WriteBackHealth{Pending: h.Pending, AwaitingPerson: h.AwaitingPerson, Failed: h.Failed, Applied: h.Applied}
	if h.Pending > 0 {
		lag := now.Sub(h.OldestPending).Seconds()
		out.LagSeconds = &lag
	}
	return out, nil
}
