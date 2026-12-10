package alerts

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
)

// Outcomes are how a person closes an alert case: something was done about it, or it was noise.
var Outcomes = []string{"actioned", "dismissed"}

// Resolution is a person's outcome on an alert case.
type Resolution struct {
	Outcome    string  `json:"outcome"`
	ReasonCode *string `json:"reason_code"` // Optional: the operator's own label for what was done.
	Note       string  `json:"note"`
}

var outcomeActions = map[string]domain.AuditAction{
	"actioned":  domain.ActionActioned,
	"dismissed": domain.ActionDismissed,
}

// Resolve closes an alert case for the current opening. Only its assignee may, while triaging.
// The customer's withdrawals are re-checked (the alert no longer holds them), and a Slack alert
// gets the outcome posted back to its thread.
func (e Env) Resolve(ctx context.Context, id uuid.UUID, r Resolution) (db.Case, error) {
	c, err := e.Q.GetCaseForUpdate(ctx, id)
	if err != nil {
		return db.Case{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No case with this ID."})
	}
	if c.CaseType != "alert" {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "id", Code: "not_resolvable", Message: "Not an alert case."})
	}
	if c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID || c.Status != "triaging" {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_resolve",
			Message: "Claim the case first; only its assignee closes it, while triaging."})
	}
	var problems []domain.Problem
	if outcomeActions[r.Outcome] == "" {
		problems = append(problems, domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "Actioned or dismissed."})
	}
	if strings.TrimSpace(r.Note) == "" || len(r.Note) > 2000 {
		problems = append(problems, domain.Problem{Field: "note", Code: "note_required", Message: "Say what you did and why, in up to 2,000 characters."})
	}
	if r.ReasonCode != nil && (strings.TrimSpace(*r.ReasonCode) == "" || len(*r.ReasonCode) > 64) {
		problems = append(problems, domain.Problem{Field: "reason_code", Code: "invalid_reason_code", Message: "Up to 64 characters."})
	}
	if len(problems) > 0 {
		return db.Case{}, domain.Invalid(problems...)
	}
	note := strings.TrimSpace(r.Note)
	_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: id, Outcome: r.Outcome, ReasonCode: r.ReasonCode, Note: note,
		ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	})
	if err != nil {
		return db.Case{}, err
	}
	err = lifecycle.MoveCase(ctx, e.Q, &c, r.Outcome, c.AssigneeID, outcomeActions[r.Outcome],
		map[string]any{"note": note, "reason_code": r.ReasonCode, "opening": c.Opening}, e.Actor, e.Now)
	if err != nil {
		return db.Case{}, err
	}
	if _, err := e.recheck(ctx, c.CustomerID, fmt.Sprintf("alert:%s:closed:%d", id, c.Opening)); err != nil {
		return db.Case{}, err
	}
	subject, err := e.Q.GetAlertCase(ctx, id)
	if err != nil {
		return db.Case{}, err
	}
	if a := subject.AlertCase; a.SlackChannel != nil && a.SlackTs != nil {
		text := fmt.Sprintf("Case %s %s by %s: %s", id.String()[:8], r.Outcome, e.Actor.ID, note)
		_, err := e.Q.InsertSlackOutbox(ctx, db.InsertSlackOutboxParams{
			CaseID: id, Opening: c.Opening, Channel: *a.SlackChannel, ThreadTs: *a.SlackTs, Text: text, CreatedAt: e.Now,
		})
		if err != nil && !isNoRows(err) {
			return db.Case{}, err
		}
	}
	return c, nil
}
