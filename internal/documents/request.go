package documents

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Env is what working a request needs: the caller's transaction, clock, actor and role, and the
// name of the KYC vendor requests go to.
type Env struct {
	Q      *db.Queries
	Now    time.Time
	Actor  lifecycle.Actor
	Role   domain.Role
	Vendor string
}

// Worker is the actor for what the system does on its own: vendor calls, reminders, expiry.
var Worker = lifecycle.Actor{ID: domain.ActorDocuments}

// ReasonCodes: why documents are asked for (reason_codes rows for document_request).
var ReasonCodes = []string{"kyc_refresh", "name_mismatch", "address_mismatch", "source_of_funds", "restriction_review"}

// NewRequest is a person asking for documents from the case they're working.
type NewRequest struct {
	Documents         []string `json:"documents"`
	ReasonCode        string   `json:"reason_code"`
	Reason            string   `json:"reason"` // Internal: never put in a customer message.
	DeadlineDays      int32    `json:"deadline_days"`
	ProposeUnrestrict bool     `json:"propose_unrestrict"` // On acceptance, propose lifting a restriction.
}

// Requested is the new request case and the message drafted for it.
type Requested struct {
	RequestID uuid.UUID `json:"request_id"`
	MessageID uuid.UUID `json:"message_id"`
}

func (n NewRequest) problems() []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if len(n.Documents) == 0 {
		add("documents", "documents_required", "Ask for at least one document.")
	}
	seen := map[string]bool{}
	for _, kind := range n.Documents {
		if !slices.Contains(Kinds, kind) {
			add("documents", "invalid_document", "Each is one of photo_id, selfie, proof_of_address or bank_statement.")
		} else if seen[kind] {
			add("documents", "duplicate_document", "Ask for each document once.")
		}
		seen[kind] = true
	}
	if !slices.Contains(ReasonCodes, n.ReasonCode) {
		add("reason_code", "invalid_reason_code", "One of "+strings.Join(ReasonCodes, ", ")+".")
	}
	if strings.TrimSpace(n.Reason) == "" || len(n.Reason) > 2000 {
		add("reason", "reason_required", "Say why, in up to 2,000 characters. The customer never sees this.")
	}
	if n.DeadlineDays < 1 || n.DeadlineDays > 60 {
		add("deadline_days", "invalid_deadline", "Between 1 and 60 days.")
	}
	return problems
}

func isPerson(role domain.Role) bool {
	return role == domain.RoleReviewer || role == domain.RoleOpsAdmin || role == domain.RoleFinanceCompliance
}

// Request opens a document request from a case, with the request message drafted for a person to
// send. The vendor request is created by the worker after this commits.
func (e Env) Request(ctx context.Context, fromCaseID uuid.UUID, n NewRequest) (Requested, error) {
	if !isPerson(e.Role) {
		return Requested{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_request", Message: "Reviewers, ops and compliance ask for documents."})
	}
	if problems := n.problems(); len(problems) > 0 {
		return Requested{}, domain.Invalid(problems...)
	}
	from, err := store.Optional(e.Q.GetCase(ctx, fromCaseID))
	if err != nil {
		return Requested{}, err
	}
	if from == nil || from.CustomerID == nil {
		return Requested{}, domain.Invalid(domain.Problem{Field: "case_id", Code: "no_customer_case", Message: "Ask from a case about a customer on file."})
	}
	return e.open(ctx, opening{
		customerID: *from.CustomerID, from: &from.ID, kinds: n.Documents, reasonCode: n.ReasonCode,
		reason: strings.TrimSpace(n.Reason), days: n.DeadlineDays, proposeUnrestrict: n.ProposeUnrestrict,
		message: "request",
	})
}

type opening struct {
	customerID, reasonCode, reason string
	from, followUpOf               *uuid.UUID
	kinds                          []string
	days                           int32
	proposeUnrestrict              bool
	message                        string // request, or follow_up
	rejected                       []db.DocumentItem
}

func (e Env) open(ctx context.Context, o opening) (Requested, error) {
	id := uuid.New()
	err := e.Q.InsertCase(ctx, db.InsertCaseParams{
		ID: id, CaseType: "document_request", CustomerID: &o.customerID, Status: "requested", CreatedBy: e.Actor.ID, OpenedAt: e.Now,
	})
	if err != nil {
		return Requested{}, err
	}
	err = e.Q.InsertDocumentRequest(ctx, db.InsertDocumentRequestParams{
		ID: id, CustomerID: o.customerID, ReasonCode: o.reasonCode, Reason: o.reason, RequestedFrom: o.from,
		FollowUpOf: o.followUpOf, ProposeUnrestrict: o.proposeUnrestrict, DeadlineDays: o.days,
		RequestedBy: e.Actor.ID, RequestedAt: e.Now, Vendor: e.Vendor, IdempotencyKey: uuid.New(),
	})
	if err != nil {
		return Requested{}, err
	}
	for _, kind := range o.kinds {
		if _, err := e.Q.InsertDocumentItem(ctx, db.InsertDocumentItemParams{RequestID: id, Kind: kind}); err != nil {
			return Requested{}, err
		}
	}
	if o.from != nil {
		if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: id, LinkedCaseID: *o.from, Reason: "opened_from"}); err != nil {
			return Requested{}, err
		}
	}
	if o.followUpOf != nil {
		if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: id, LinkedCaseID: *o.followUpOf, Reason: "follow_up_of"}); err != nil {
			return Requested{}, err
		}
	}
	err = lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionDocumentsRequested, map[string]any{
		"documents": o.kinds, "reason_code": o.reasonCode, "reason": o.reason, "deadline_days": o.days,
		"from_case_id": o.from, "follow_up_of": o.followUpOf, "propose_unrestrict": o.proposeUnrestrict,
	})
	if err != nil {
		return Requested{}, err
	}
	values := map[string]string{"documents": bulleted(o.kinds), "deadline_days": fmt.Sprint(o.days)}
	template := "document_request"
	if o.message == "follow_up" {
		template = "document_follow_up"
		var lines []string
		for _, item := range o.rejected {
			lines = append(lines, fmt.Sprintf("• %s: %s", kindWords[item.Kind], derefOr(item.RejectReason, "")))
		}
		values["rejected"] = strings.Join(lines, "\n")
	}
	messageID, err := e.draft(ctx, id, o.customerID, o.message, template, values)
	return Requested{RequestID: id, MessageID: messageID}, err
}

func bulleted(kinds []string) string {
	lines := make([]string, 0, len(kinds))
	for _, k := range kinds {
		lines = append(lines, "• "+kindWords[k])
	}
	return strings.Join(lines, "\n")
}

// draft writes a message from the template in force, for a person to read, edit and send.
func (e Env) draft(ctx context.Context, caseID uuid.UUID, customerID, kind, template string, values map[string]string) (uuid.UUID, error) {
	templates, err := CurrentTemplates(ctx, e.Q)
	if err != nil {
		return uuid.Nil, err
	}
	customer, err := e.Q.GetCustomer(ctx, customerID)
	if err != nil {
		return uuid.Nil, err
	}
	values["customer_name"] = firstName(customer.FullName)
	t := templates[template]
	id := uuid.New()
	_, err = e.Q.InsertOutboundMessage(ctx, db.InsertOutboundMessageParams{
		ID: id, CaseID: caseID, CustomerID: customerID, Kind: kind, Template: template, TemplateVersion: t.Version,
		Subject: render(t.Subject, values), Body: render(t.Body, values), DraftedBy: e.Actor.ID, DraftedAt: e.Now,
		IdempotencyKey: uuid.New(),
	})
	if err != nil {
		return uuid.Nil, err
	}
	return id, lifecycle.Record(ctx, e.Q, caseID, e.Actor, domain.ActionMessageDrafted, map[string]any{
		"message_id": id, "kind": kind, "template": template, "template_version": t.Version,
	})
}

func firstName(full string) string {
	if fields := strings.Fields(full); len(fields) > 0 {
		return fields[0]
	}
	return "there"
}

func derefOr(s *string, fallback string) string {
	if s == nil {
		return fallback
	}
	return *s
}
