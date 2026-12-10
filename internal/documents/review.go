package documents

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/actions"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// reviewers claim and decide documents. Ops is the risk lead: they handle expired requests.
func isReviewer(role domain.Role) bool {
	return role == domain.RoleReviewer || role == domain.RoleFinanceCompliance
}

func (e Env) load(ctx context.Context, id uuid.UUID) (db.DocumentRequest, db.Case, error) {
	c, err := store.Optional(e.Q.GetCaseForUpdate(ctx, id))
	if err != nil {
		return db.DocumentRequest{}, db.Case{}, err
	}
	if c == nil || c.CaseType != "document_request" {
		return db.DocumentRequest{}, db.Case{}, cases.NotYours()
	}
	r, err := e.Q.GetDocumentRequestForUpdate(ctx, id)
	return r, *c, err
}

// Claim takes a request whose documents have all arrived, to review them.
func (e Env) Claim(ctx context.Context, id uuid.UUID) (db.Case, error) {
	if !isReviewer(e.Role) {
		return db.Case{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_review", Message: "Reviewers and compliance review documents."})
	}
	_, c, err := e.load(ctx, id)
	if err != nil {
		return db.Case{}, err
	}
	switch {
	case c.Status == "under_review" && c.AssigneeID != nil && *c.AssigneeID != e.Actor.ID:
		return db.Case{}, domain.Conflict(domain.Problem{Field: "id", Code: "already_claimed", Message: *c.AssigneeID + " is already reviewing this."})
	case c.Status == "requested":
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_received", Message: "Not every document has arrived yet."})
	}
	return cases.Claim(ctx, e.Q, id, e.Actor, e.Now)
}

func (e Env) mine(c db.Case) error {
	if c.Status != "under_review" || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_review", Message: "Claim the request first; only its reviewer records checks and decisions."})
	}
	return nil
}

func (e Env) item(ctx context.Context, requestID uuid.UUID, itemID int64) (db.DocumentItem, error) {
	item, err := store.Optional(e.Q.GetDocumentItemForUpdate(ctx, db.GetDocumentItemForUpdateParams{ID: itemID, RequestID: requestID}))
	if err != nil {
		return db.DocumentItem{}, err
	}
	if item == nil {
		return db.DocumentItem{}, domain.NotFound(domain.Problem{Field: "item_id", Code: "not_found", Message: "No such document on this request."})
	}
	return *item, nil
}

// CheckAnswer is the reviewer's answer to one checklist line.
type CheckAnswer struct {
	Check  string  `json:"check"`
	Result string  `json:"result"` // pass or fail
	Note   *string `json:"note"`   // Needed for a fail.
}

// Check records one checklist answer beside what the vendor said. The reviewer's answer stands;
// a disagreement with the vendor is recorded and audited.
func (e Env) Check(ctx context.Context, id uuid.UUID, itemID int64, a CheckAnswer) (db.DocumentCheck, error) {
	_, c, err := e.load(ctx, id)
	if err != nil {
		return db.DocumentCheck{}, err
	}
	if err := e.mine(c); err != nil {
		return db.DocumentCheck{}, err
	}
	item, err := e.item(ctx, id, itemID)
	if err != nil {
		return db.DocumentCheck{}, err
	}
	if item.State != "received" {
		return db.DocumentCheck{}, domain.Conflict(domain.Problem{Field: "item_id", Code: "already_decided", Message: "This document is already decided."})
	}
	checklist, err := checklistFor(ctx, e.Q, item.Kind)
	if err != nil {
		return db.DocumentCheck{}, err
	}
	note := strings.TrimSpace(derefOr(a.Note, ""))
	switch {
	case !slices.Contains(checklist, a.Check):
		return db.DocumentCheck{}, domain.Invalid(domain.Problem{Field: "check", Code: "invalid_check", Message: "For this document: " + strings.Join(checklist, ", ") + "."})
	case a.Result != "pass" && a.Result != "fail":
		return db.DocumentCheck{}, domain.Invalid(domain.Problem{Field: "result", Code: "invalid_result", Message: "pass or fail."})
	case a.Result == "fail" && note == "":
		return db.DocumentCheck{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say what doesn't match."})
	case len(note) > 2000:
		return db.DocumentCheck{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_too_long", Message: "Up to 2,000 characters."})
	}
	vendorSaid := vendorAnswer(item, a.Check)
	var notePtr *string
	if note != "" {
		notePtr = &note
	}
	row, err := e.Q.InsertDocumentCheck(ctx, db.InsertDocumentCheckParams{
		ItemID: item.ID, Kind: item.Kind, CheckName: a.Check, Result: a.Result, Note: notePtr,
		VendorSaid: vendorSaid, CheckedBy: e.Actor.ID, CheckedAt: e.Now,
	})
	if err != nil {
		return db.DocumentCheck{}, err
	}
	details := map[string]any{"item_id": item.ID, "kind": item.Kind, "check": a.Check, "result": a.Result, "note": notePtr, "vendor_said": vendorSaid}
	if err := lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionDocumentChecked, details); err != nil {
		return db.DocumentCheck{}, err
	}
	if row.Disagrees != nil && *row.Disagrees {
		return row, lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionVendorDisagreement, details)
	}
	return row, nil
}

// vendorAnswer is the vendor's finding for a check, as pass or fail; nil when it gave none (a
// document attached by hand, or a check the vendor doesn't make).
func vendorAnswer(item db.DocumentItem, check string) *string {
	if item.VendorFindings == nil {
		return nil
	}
	var findings map[string]bool
	if json.Unmarshal(item.VendorFindings, &findings) != nil {
		return nil
	}
	ok, given := findings[check]
	if !given {
		return nil
	}
	answer := "fail"
	if ok {
		answer = "pass"
	}
	return &answer
}

// ItemDecision accepts or rejects one document.
type ItemDecision struct {
	Outcome string  `json:"outcome"` // accept or reject
	Reason  *string `json:"reason"`  // Needed to reject; it goes into the follow-up message draft.
}

// DecideItem accepts a document whose checks all passed, or rejects it with a reason.
func (e Env) DecideItem(ctx context.Context, id uuid.UUID, itemID int64, d ItemDecision) (db.DocumentItem, error) {
	_, c, err := e.load(ctx, id)
	if err != nil {
		return db.DocumentItem{}, err
	}
	if err := e.mine(c); err != nil {
		return db.DocumentItem{}, err
	}
	item, err := e.item(ctx, id, itemID)
	if err != nil {
		return db.DocumentItem{}, err
	}
	if item.State != "received" {
		return db.DocumentItem{}, domain.Conflict(domain.Problem{Field: "item_id", Code: "already_decided", Message: "This document is already decided."})
	}
	reason := strings.TrimSpace(derefOr(d.Reason, ""))
	params := db.DecideDocumentItemParams{ID: item.ID, DecidedBy: &e.Actor.ID, DecidedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}}
	action := domain.ActionDocumentAccepted
	switch d.Outcome {
	case "accept":
		missing, err := e.unpassed(ctx, id, item)
		if err != nil {
			return db.DocumentItem{}, err
		}
		if len(missing) > 0 {
			return db.DocumentItem{}, domain.Conflict(domain.Problem{Field: "outcome", Code: "checks_not_passed",
				Message: "Every check must pass first. Not passed: " + strings.Join(missing, ", ") + "."})
		}
		params.State = "accepted"
	case "reject":
		if reason == "" || len(reason) > 2000 {
			return db.DocumentItem{}, domain.Invalid(domain.Problem{Field: "reason", Code: "reason_required", Message: "Say why, in up to 2,000 characters; the customer's follow-up uses it."})
		}
		params.State, params.RejectReason, action = "rejected", &reason, domain.ActionDocumentRejected
	default:
		return db.DocumentItem{}, domain.Invalid(domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "accept or reject."})
	}
	if err := e.Q.DecideDocumentItem(ctx, params); err != nil {
		return db.DocumentItem{}, err
	}
	item.State, item.RejectReason = params.State, params.RejectReason
	return item, lifecycle.Record(ctx, e.Q, id, e.Actor, action, map[string]any{"item_id": item.ID, "kind": item.Kind, "reason": params.RejectReason})
}

// unpassed lists the checks on a document whose latest answer isn't a pass.
func (e Env) unpassed(ctx context.Context, requestID uuid.UUID, item db.DocumentItem) ([]string, error) {
	checklist, err := checklistFor(ctx, e.Q, item.Kind)
	if err != nil {
		return nil, err
	}
	checks, err := e.Q.ListDocumentChecks(ctx, requestID)
	if err != nil {
		return nil, err
	}
	latest := map[string]string{}
	for _, c := range checks {
		if c.ItemID == item.ID {
			latest[c.CheckName] = c.Result // Rows come oldest first: the last one wins.
		}
	}
	var missing []string
	for _, check := range checklist {
		if latest[check] != "pass" {
			missing = append(missing, check)
		}
	}
	return missing, nil
}

// Resolution closes the review once every document is decided.
type Resolution struct {
	Note string `json:"note"`
}

// Resolved is what closing the review did.
type Resolved struct {
	Outcome    string            `json:"outcome"` // accepted or rejected
	FollowUpID *uuid.UUID        `json:"follow_up_id"`
	Proposal   *actions.Proposed `json:"proposal"`
}

// Resolve closes the request: accepted if every document is, otherwise rejected with a follow-up
// request drafted for the rejected ones. An accepted request that asked for it proposes lifting
// the restriction, which someone else must still approve.
func (e Env) Resolve(ctx context.Context, id uuid.UUID, r Resolution) (Resolved, error) {
	request, c, err := e.load(ctx, id)
	if err != nil {
		return Resolved{}, err
	}
	if err := e.mine(c); err != nil {
		return Resolved{}, err
	}
	note := strings.TrimSpace(r.Note)
	if note == "" || len(note) > 2000 {
		return Resolved{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say what you checked, in up to 2,000 characters."})
	}
	items, err := e.Q.ListDocumentItems(ctx, id)
	if err != nil {
		return Resolved{}, err
	}
	var rejected []db.DocumentItem
	for _, item := range items {
		switch item.State {
		case "rejected":
			rejected = append(rejected, item)
		case "received", "requested":
			return Resolved{}, domain.Conflict(domain.Problem{Field: "items", Code: "undecided_documents", Message: "Accept or reject every document first."})
		}
	}
	out := Resolved{Outcome: "accepted"}
	action := domain.ActionDocumentsAccepted
	if len(rejected) > 0 {
		out.Outcome, action = "rejected", domain.ActionDocumentsRejected
	}
	_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: id, Outcome: out.Outcome, Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	})
	if err != nil {
		return Resolved{}, err
	}
	if err := lifecycle.MoveCase(ctx, e.Q, &c, out.Outcome, c.AssigneeID, action, map[string]any{"note": note}, e.Actor, e.Now); err != nil {
		return Resolved{}, err
	}
	if len(rejected) > 0 {
		kinds := make([]string, 0, len(rejected))
		for _, item := range rejected {
			kinds = append(kinds, item.Kind)
		}
		followUp, err := e.open(ctx, opening{
			customerID: request.CustomerID, from: request.RequestedFrom, followUpOf: &id, kinds: kinds,
			reasonCode: request.ReasonCode, reason: request.Reason, days: request.DeadlineDays,
			proposeUnrestrict: request.ProposeUnrestrict, message: "follow_up", rejected: rejected,
		})
		if err != nil {
			return Resolved{}, err
		}
		out.FollowUpID = &followUp.RequestID
		return out, lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionFollowUpRequested, map[string]any{"follow_up_id": followUp.RequestID, "documents": kinds})
	}
	if request.ProposeUnrestrict {
		proposed, err := actions.Env{Q: e.Q, Now: e.Now, Actor: e.Actor, Role: e.Role, Mode: "api"}.Propose(ctx, actions.Proposal{
			FromCaseID: id, Action: "unrestrict",
			Reason: fmt.Sprintf("Every requested document was accepted (%d). %s", len(items), note),
		})
		if err != nil {
			return Resolved{}, err
		}
		out.Proposal = &proposed
	}
	return out, nil
}

// Attach records a document the customer sent another way (by email), by the reference the
// operator's staff got when they uploaded it to the vendor. A person does it, with a note.
type Attach struct {
	DocumentRef string `json:"document_ref"`
	Note        string `json:"note"`
}

func (e Env) Attach(ctx context.Context, id uuid.UUID, itemID int64, a Attach) (db.DocumentItem, error) {
	if !isPerson(e.Role) {
		return db.DocumentItem{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_attach", Message: "Reviewers, ops and compliance attach documents."})
	}
	_, c, err := e.load(ctx, id)
	if err != nil {
		return db.DocumentItem{}, err
	}
	if c.Status != "requested" {
		return db.DocumentItem{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_waiting", Message: "Documents are attached while the request is waiting for them."})
	}
	item, err := e.item(ctx, id, itemID)
	if err != nil {
		return db.DocumentItem{}, err
	}
	ref, note := strings.TrimSpace(a.DocumentRef), strings.TrimSpace(a.Note)
	switch {
	case item.State != "requested":
		return db.DocumentItem{}, domain.Conflict(domain.Problem{Field: "item_id", Code: "already_received", Message: "This document has already arrived."})
	case ref == "" || len(ref) > 200:
		return db.DocumentItem{}, domain.Invalid(domain.Problem{Field: "document_ref", Code: "reference_required", Message: "The vendor's reference for the document, up to 200 characters."})
	case note == "" || len(note) > 2000:
		return db.DocumentItem{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say how it arrived, e.g. by email on a date."})
	}
	err = e.Q.ReceiveDocumentItem(ctx, db.ReceiveDocumentItemParams{
		ID: item.ID, VendorDocumentRef: &ref, ReceivedVia: ptr("manual"), ReceivedAt: pgtype.Timestamptz{Time: e.Now, Valid: true},
		AttachedBy: &e.Actor.ID, AttachNote: &note,
	})
	if err != nil {
		return db.DocumentItem{}, err
	}
	if err := lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionDocumentAttached, map[string]any{"item_id": item.ID, "kind": item.Kind, "document_ref": ref, "note": note}); err != nil {
		return db.DocumentItem{}, err
	}
	return item, receivedIfComplete(ctx, e.Q, &c, e.Actor, e.Now)
}

// receivedIfComplete moves a request to received once every document has arrived.
func receivedIfComplete(ctx context.Context, q *db.Queries, c *db.Case, actor lifecycle.Actor, now time.Time) error {
	items, err := q.ListDocumentItems(ctx, c.ID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.State == "requested" {
			return nil
		}
	}
	return lifecycle.MoveCase(ctx, q, c, "received", nil, domain.ActionDocumentsReceived, map[string]any{"documents": len(items)}, actor, now)
}

// OverdueFix is how the risk lead closes an expired request's task.
type OverdueFix struct {
	Outcome string `json:"outcome"` // resolved or dismissed
	Note    string `json:"note"`
}

// ResolveOverdue closes the risk lead's task for an expired request, with a note saying what was
// done. The expired request itself stays expired: it is never turned into "fine".
func (e Env) ResolveOverdue(ctx context.Context, caseID uuid.UUID, f OverdueFix) (db.Case, error) {
	c, err := store.Optional(e.Q.GetCaseForUpdate(ctx, caseID))
	if err != nil {
		return db.Case{}, err
	}
	if c == nil || c.CaseType != "document_overdue" {
		return db.Case{}, cases.NotYours()
	}
	if c.Status != "triaging" || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_resolve", Message: "Claim the task first."})
	}
	note := strings.TrimSpace(f.Note)
	if note == "" || len(note) > 2000 {
		return db.Case{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say what you did, in up to 2,000 characters."})
	}
	action := domain.ActionResolved
	switch f.Outcome {
	case "resolved":
	case "dismissed":
		action = domain.ActionDismissed
	default:
		return db.Case{}, domain.Invalid(domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "resolved or dismissed."})
	}
	_, err = e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: caseID, Outcome: f.Outcome, Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	})
	if err != nil {
		return db.Case{}, err
	}
	return *c, lifecycle.MoveCase(ctx, e.Q, c, f.Outcome, c.AssigneeID, action, map[string]any{"note": note}, e.Actor, e.Now)
}

func checklistFor(ctx context.Context, q *db.Queries, kind string) ([]string, error) {
	rows, err := q.DocumentChecklist(ctx)
	var out []string
	for _, row := range rows {
		if row.Kind == kind {
			out = append(out, row.CheckName)
		}
	}
	return out, err
}

func ptr[T any](v T) *T { return &v }
