package actions

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// mayApprove: the category's roles, never the person who proposed it.
func (e Env) mayApprove(ctx context.Context, a db.AccountAction) (bool, string, error) {
	rule, err := e.Q.GetActionRule(ctx, a.Category)
	if err != nil {
		return false, "", err
	}
	if !slices.Contains(rule.ApproverRoles, string(e.Role)) {
		return false, fmt.Sprintf("This action needs approval by %s.", strings.Join(roleWords(rule.ApproverRoles), " or ")), nil
	}
	if a.ProposedBy == e.Actor.ID {
		return false, "You proposed this action; someone else approves it.", nil
	}
	return true, "", nil
}

func roleWords(roles []string) []string {
	words := map[string]string{"reviewer": "a reviewer", "ops_admin": "ops", "finance_compliance": "Compliance"}
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, words[r])
	}
	return out
}

func (e Env) load(ctx context.Context, id uuid.UUID) (db.AccountAction, db.Case, error) {
	c, err := store.Optional(e.Q.GetCaseForUpdate(ctx, id))
	if err != nil {
		return db.AccountAction{}, db.Case{}, err
	}
	if c == nil || c.CaseType != "account_action" {
		return db.AccountAction{}, db.Case{}, cases.NotYours()
	}
	row, err := e.Q.GetAccountAction(ctx, id)
	return row.AccountAction, *c, err
}

// Claim takes an action to review it. Only someone who may approve it can claim it, so it
// never sits with a person who can't decide it.
func (e Env) Claim(ctx context.Context, id uuid.UUID) (db.Case, error) {
	a, c, err := e.load(ctx, id)
	if err != nil {
		return db.Case{}, err
	}
	// Taken already: say who has it, in words, rather than the lifecycle's refusal.
	if c.Status == "claimed" && c.AssigneeID != nil && *c.AssigneeID != e.Actor.ID {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "id", Code: "already_claimed", Message: *c.AssigneeID + " is already deciding this."})
	}
	ok, why, err := e.mayApprove(ctx, a)
	if err != nil {
		return db.Case{}, err
	}
	if !ok {
		return db.Case{}, domain.Forbidden(domain.Problem{Field: "id", Code: "not_your_approval", Message: why})
	}
	return cases.Claim(ctx, e.Q, id, e.Actor, e.Now)
}

// Decision is a person's call on a proposed action.
type Decision struct {
	Outcome string `json:"outcome"` // approve or reject
	// The evidence hash on the approver's screen: a decision on evidence that changed since is refused.
	EvidenceHash string  `json:"evidence_hash"`
	Note         *string `json:"note"` // Needed to reject, and to override an open document case.
}

// Decided is the result, and what happens next.
type Decided struct {
	Case      db.Case   `json:"-"`
	Outcome   string    `json:"outcome"`
	WriteBack string    `json:"write_back"` // pending, awaiting_person, not_needed, done
	Rejected  []string  `json:"withdrawals_rejected,omitempty"`
	LeftAlone []string  `json:"withdrawals_left,omitempty"`
	Rechecked int       `json:"withdrawals_rechecked"`
	ActionID  uuid.UUID `json:"action_id"`
}

// Decide approves or rejects a claimed action. An approval of an account change creates its
// write-back in this transaction; the call to the operator happens only after this commits.
func (e Env) Decide(ctx context.Context, id uuid.UUID, d Decision) (Decided, error) {
	a, c, err := e.load(ctx, id)
	if err != nil {
		return Decided{}, err
	}
	if c.Status != "claimed" || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return Decided{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_decide",
			Message: "Claim the action first; only its assignee decides it."})
	}
	ok, why, err := e.mayApprove(ctx, a)
	if err != nil {
		return Decided{}, err
	}
	if !ok {
		return Decided{}, domain.Forbidden(domain.Problem{Field: "id", Code: "not_your_approval", Message: why})
	}
	note := ""
	if d.Note != nil {
		note = strings.TrimSpace(*d.Note)
	}
	if len(note) > 2000 {
		return Decided{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_too_long", Message: "Up to 2,000 characters."})
	}
	switch d.Outcome {
	case "reject":
		if note == "" {
			return Decided{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say why you're rejecting it."})
		}
		return e.close(ctx, a, c, "rejected", note, domain.ActionActionRejected)
	case "approve":
	default:
		return Decided{}, domain.Invalid(domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "Approve or reject."})
	}
	if d.EvidenceHash != a.EvidenceHash {
		return Decided{}, stale("The evidence on your screen isn't the evidence on file; reload the action.")
	}
	if a.Action == "reject_withdrawals" {
		return e.rejectWithdrawals(ctx, a, c, note)
	}
	if a.Action == "unrestrict" {
		documents, err := e.Q.OpenDocumentCasesForCustomer(ctx, &a.CustomerID)
		if err != nil {
			return Decided{}, err
		}
		if len(documents) > 0 && note == "" {
			return Decided{}, domain.Conflict(domain.Problem{Field: "note", Code: "document_case_open",
				Message: fmt.Sprintf("A document case (%s) is still open. Wait for it, or write an override note.", documents[0].ID.String()[:8])})
		}
	}
	if note == "" {
		note = "Approved as proposed."
	}
	decided, err := e.close(ctx, a, c, "approved", note, domain.ActionActionApproved)
	if err != nil {
		return Decided{}, err
	}
	state := "pending"
	if e.Mode == "manual" {
		state = "awaiting_person"
	}
	_, err = e.Q.InsertWriteBack(ctx, db.InsertWriteBackParams{
		ActionID: id, IdempotencyKey: uuid.New(), Mode: e.modeOrAPI(), State: state, NextAttemptAt: e.Now,
	})
	if err != nil {
		return Decided{}, err
	}
	decided.WriteBack = state
	return decided, nil
}

func (e Env) modeOrAPI() string {
	if e.Mode == "manual" {
		return "manual"
	}
	return "api"
}

func stale(message string) error {
	return domain.Conflict(domain.Problem{Field: "evidence_hash", Code: "evidence_changed", Message: message})
}

// close records the person's resolution and moves the action, audited.
func (e Env) close(ctx context.Context, a db.AccountAction, c db.Case, to, note string, action domain.AuditAction) (Decided, error) {
	_, err := e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: a.ID, Outcome: to, Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	})
	if err != nil {
		return Decided{}, err
	}
	err = lifecycle.MoveCase(ctx, e.Q, &c, to, c.AssigneeID, action,
		map[string]any{"note": note, "action": a.Action, "category": a.Category, "evidence_hash": a.EvidenceHash}, e.Actor, e.Now)
	if err != nil {
		return Decided{}, err
	}
	return Decided{Case: c, Outcome: to, WriteBack: "not_needed", ActionID: a.ID}, nil
}
