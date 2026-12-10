package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/documents"
	"payoutreview/internal/domain"
	"payoutreview/internal/processor"
	"payoutreview/internal/store"
)

func (s *Server) documentsEnv(r *http.Request, q *db.Queries, caller auth.Caller) documents.Env {
	vendor := "none"
	if s.vendor != nil {
		vendor = s.vendor.Name()
	}
	return documents.Env{Q: q, Now: s.now(), Actor: actor(r, caller), Role: caller.Role, Vendor: vendor}
}

// documentPage is a request with its links and audit trail.
type documentPage struct {
	*documents.Detail
	Links []caseLink            `json:"links"`
	Audit []processor.CaseEvent `json:"audit"`
}

func (s *Server) documentPage(r *http.Request, q *db.Queries, id uuid.UUID) (*documentPage, error) {
	detail, err := documents.Detailed(r.Context(), q, id)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, cases.NotYours()
	}
	page := &documentPage{Detail: detail, Audit: []processor.CaseEvent{}}
	if page.Links, err = s.links(r, q, id); err != nil {
		return nil, err
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	for _, event := range audit {
		page.Audit = append(page.Audit, processor.EventOf(event))
	}
	return page, err
}

func pathItemID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil || id < 1 {
		return 0, domain.Invalid(domain.Problem{Field: "item", Code: "invalid_item", Message: "Use the document's numeric ID."})
	}
	return id, nil
}

// POST /cases/{id}/document-requests: ask for documents from a case. The vendor request is
// created by the worker once this commits.
func (s *Server) requestDocuments(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	if s.vendor == nil {
		// Refused rather than queued: a request no vendor will ever receive would sit unanswered.
		return domain.Unavailable(domain.Problem{Field: "vendor", Code: "no_vendor",
			Message: "No KYC vendor is connected on this deployment, so documents can't be requested here. Ask the customer through your usual process."})
	}
	var body documents.NewRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var out documents.Requested
	err = s.inTx(r, func(q *db.Queries) error {
		out, err = s.documentsEnv(r, q, caller).Request(r.Context(), id, body)
		return err
	})
	if err != nil {
		return err
	}
	s.documentWorker.Kick()
	writeJSON(w, http.StatusCreated, out)
	return nil
}

// documentQueue is the list page: requests, and the vendor and helpdesk in use.
type documentQueue struct {
	Items    []documents.Request `json:"items"`
	Vendor   string              `json:"vendor"`
	Helpdesk string              `json:"helpdesk"`
}

// GET /document-requests?state=open|closed|all
func (s *Server) listDocumentRequests(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	statuses := []string{"requested", "received", "under_review"}
	switch r.URL.Query().Get("state") {
	case "", "open":
	case "closed":
		statuses = []string{"accepted", "rejected", "expired"}
	case "all":
		statuses = []string{"requested", "received", "under_review", "accepted", "rejected", "expired"}
	default:
		return domain.Invalid(domain.Problem{Field: "state", Code: "invalid_state", Message: "open, closed or all."})
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		items, err := documents.List(r.Context(), q, statuses)
		queue := documentQueue{Items: items, Vendor: "none", Helpdesk: "none"}
		if s.vendor != nil {
			queue.Vendor = s.vendor.Name()
		}
		if s.helpdesk != nil {
			queue.Helpdesk = s.helpdesk.Name()
		}
		return queue, err
	})
}

func (s *Server) getDocumentRequest(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) { return s.documentPage(r, q, id) })
}

// documentChange runs one change to a request and answers with the request's page.
func (s *Server) documentChange(w http.ResponseWriter, r *http.Request, caller auth.Caller, body any,
	change func(ctx context.Context, e documents.Env, id uuid.UUID, item int64) error) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var item int64
	if r.PathValue("item") != "" {
		if item, err = pathItemID(r); err != nil {
			return err
		}
	}
	if body != nil {
		if err := decodeJSON(r, body); err != nil {
			return err
		}
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if err := change(r.Context(), s.documentsEnv(r, q, caller), id, item); err != nil {
			return nil, err
		}
		return s.documentPage(r, q, id)
	})
}

func (s *Server) claimDocumentRequest(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	return s.documentChange(w, r, caller, nil, func(ctx context.Context, e documents.Env, id uuid.UUID, _ int64) error {
		_, err := e.Claim(ctx, id)
		return err
	})
}

func (s *Server) checkDocument(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var answer documents.CheckAnswer
	return s.documentChange(w, r, caller, &answer, func(ctx context.Context, e documents.Env, id uuid.UUID, item int64) error {
		_, err := e.Check(ctx, id, item, answer)
		return err
	})
}

func (s *Server) decideDocument(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var decision documents.ItemDecision
	return s.documentChange(w, r, caller, &decision, func(ctx context.Context, e documents.Env, id uuid.UUID, item int64) error {
		_, err := e.DecideItem(ctx, id, item, decision)
		return err
	})
}

func (s *Server) attachDocument(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var attach documents.Attach
	return s.documentChange(w, r, caller, &attach, func(ctx context.Context, e documents.Env, id uuid.UUID, item int64) error {
		_, err := e.Attach(ctx, id, item, attach)
		return err
	})
}

// resolvedPage is the outcome of closing a review, and the request after it.
type resolvedPage struct {
	Resolved documents.Resolved `json:"resolved"`
	Page     *documentPage      `json:"page"`
}

func (s *Server) resolveDocumentRequest(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body documents.Resolution
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var out resolvedPage
	err = s.inTx(r, func(q *db.Queries) error {
		if out.Resolved, err = s.documentsEnv(r, q, caller).Resolve(r.Context(), id, body); err != nil {
			return err
		}
		out.Page, err = s.documentPage(r, q, id)
		return err
	})
	if err != nil {
		return err
	}
	s.documentWorker.Kick() // A follow-up request goes to the vendor now.
	writeJSON(w, http.StatusOK, out)
	return nil
}

// GET /document-requests/{id}/items/{item}/link: a fresh, short-lived link to view the document
// at the vendor. Fetched each time, never stored or cached; each view is audited.
func (s *Server) documentLink(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	itemID, err := pathItemID(r)
	if err != nil {
		return err
	}
	if s.vendor == nil {
		return domain.Unavailable(domain.Problem{Field: "vendor", Code: "no_vendor", Message: "No KYC vendor is configured."})
	}
	var ref string
	err = s.inTx(r, func(q *db.Queries) error {
		page, err := s.documentPage(r, q, id)
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			if item.ID == itemID && item.DocumentRef != nil {
				ref = *item.DocumentRef
			}
		}
		if ref == "" {
			return domain.NotFound(domain.Problem{Field: "item", Code: "not_received", Message: "This document hasn't arrived yet."})
		}
		return nil
	})
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	link, err := s.vendor.ViewingLink(call, ref)
	cancel()
	if err != nil {
		return domain.Unavailable(domain.Problem{Field: "vendor", Code: "vendor_unavailable", Message: "The KYC vendor didn't give a link: " + err.Error()})
	}
	err = s.inTx(r, func(q *db.Queries) error {
		return documents.RecordView(r.Context(), q, id, itemID, ref, actor(r, caller))
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, link)
	return nil
}

// messageResult is a message after a send or discard.
type messageResult struct {
	Message documents.Message `json:"message"`
}

// POST /messages/{id}/send: a person pressed send. Their name and the exact text are recorded
// first; the helpdesk is called after that commits, and its answer recorded after.
func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body documents.Send
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	if s.helpdesk == nil {
		return domain.Unavailable(domain.Problem{Field: "helpdesk", Code: "no_helpdesk", Message: "No helpdesk is configured."})
	}
	var outgoing documents.Outgoing
	err = s.inTx(r, func(q *db.Queries) error {
		outgoing, err = s.documentsEnv(r, q, caller).StartSend(r.Context(), id, body)
		return err
	})
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	ticket, sendErr := s.helpdesk.Send(call, outgoing)
	cancel()
	var out messageResult
	err = s.inTx(r, func(q *db.Queries) error {
		m, err := s.documentsEnv(r, q, caller).FinishSend(r.Context(), id, ticket, sendErr)
		out.Message = documents.MessageOf(m)
		return err
	})
	if err != nil {
		return err
	}
	status := http.StatusOK
	if out.Message.State == "failed" {
		status = http.StatusBadGateway // Not sent: the draft stays, and send can be pressed again.
	}
	writeJSON(w, status, out)
	return nil
}

func (s *Server) discardMessage(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body noteBody
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		m, err := s.documentsEnv(r, q, caller).Discard(r.Context(), id, body.Note)
		return messageResult{Message: documents.MessageOf(m)}, err
	})
}

// overduePage is the risk lead's task for an expired request.
type overduePage struct {
	Case     cases.Case            `json:"case"`
	Request  *documents.Detail     `json:"request"`
	Why      *string               `json:"why"`
	Outcomes []string              `json:"outcomes"`
	Audit    []processor.CaseEvent `json:"audit"`
}

func (s *Server) overduePage(r *http.Request, q *db.Queries, id uuid.UUID) (*overduePage, error) {
	c, err := store.Optional(q.GetCase(r.Context(), id))
	if err != nil {
		return nil, err
	}
	if c == nil || c.CaseType != "document_overdue" {
		return nil, cases.NotYours()
	}
	page := &overduePage{Case: cases.View(*c), Outcomes: []string{"resolved", "dismissed"}, Audit: []processor.CaseEvent{}}
	linked, err := q.LinkedCaseIDs(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if len(linked) > 0 {
		if page.Request, err = documents.Detailed(r.Context(), q, linked[0]); err != nil {
			return nil, err
		}
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	for _, event := range audit {
		page.Audit = append(page.Audit, processor.EventOf(event))
		if event.Action == domain.ActionOpened && page.Why == nil {
			var details struct {
				Why string `json:"why"`
			}
			if json.Unmarshal(event.Details, &details) == nil && details.Why != "" {
				page.Why = &details.Why
			}
		}
	}
	return page, err
}

func (s *Server) getOverdue(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) { return s.overduePage(r, q, id) })
}

func (s *Server) claimOverdue(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if _, err := s.overduePage(r, q, id); err != nil {
			return nil, err
		}
		if _, err := cases.Claim(r.Context(), q, id, actor(r, caller), s.now()); err != nil {
			return nil, err
		}
		return s.overduePage(r, q, id)
	})
}

func (s *Server) resolveOverdue(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var fix documents.OverdueFix
	if err := decodeJSON(r, &fix); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if _, err := s.documentsEnv(r, q, caller).ResolveOverdue(r.Context(), id, fix); err != nil {
			return nil, err
		}
		return s.overduePage(r, q, id)
	})
}

// messageTemplates is the templates page: the wording in force, every version, and the
// placeholders each template may use.
type messageTemplates struct {
	Current      []documents.Template `json:"current"`
	History      []documents.Template `json:"history"`
	Placeholders map[string][]string  `json:"placeholders"`
}

func (s *Server) listMessageTemplates(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		current, err := documents.CurrentTemplates(r.Context(), q)
		if err != nil {
			return nil, err
		}
		out := messageTemplates{Current: []documents.Template{}, Placeholders: documents.Placeholders}
		for _, name := range documents.TemplateNames {
			out.Current = append(out.Current, current[name])
		}
		out.History, err = documents.TemplateHistory(r.Context(), q)
		return out, err
	})
}

func (s *Server) publishMessageTemplate(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var change documents.TemplateChange
	if err := decodeJSON(r, &change); err != nil {
		return err
	}
	var out documents.Template
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		out, err = s.documentsEnv(r, q, caller).PublishTemplate(r.Context(), change)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out)
	return nil
}
