package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"payoutreview/internal/actions"
	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/processor"
	"payoutreview/internal/store"
)

func (s *Server) actionsEnv(r *http.Request, q *db.Queries, caller auth.Caller) actions.Env {
	mode := "api"
	if s.admin != nil {
		mode = s.admin.Mode()
	}
	return actions.Env{
		Q: q, Now: s.now(), Actor: actor(r, caller), Role: caller.Role, Mode: mode,
	}
}

// actionPage is one action with its links and audit trail, for the action's own page.
type actionPage struct {
	*actions.Detail
	Links []caseLink            `json:"links"`
	Audit []processor.CaseEvent `json:"audit"`
}

func (s *Server) actionPage(r *http.Request, q *db.Queries, caller auth.Caller, id uuid.UUID) (*actionPage, error) {
	detail, err := s.actionsEnv(r, q, caller).Detailed(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, cases.NotYours()
	}
	page := &actionPage{Detail: detail, Links: []caseLink{}, Audit: []processor.CaseEvent{}}
	page.Links, err = s.links(r, q, id)
	if err != nil {
		return nil, err
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	if err != nil {
		return nil, err
	}
	for _, event := range audit {
		page.Audit = append(page.Audit, processor.EventOf(event))
	}
	return page, nil
}

func (s *Server) links(r *http.Request, q *db.Queries, id uuid.UUID) ([]caseLink, error) {
	rows, err := q.ListCaseLinks(r.Context(), id)
	if err != nil {
		return nil, err
	}
	out := []caseLink{}
	for _, l := range rows {
		other := l.LinkedCaseID
		if other == id {
			other = l.CaseID
		}
		out = append(out, caseLink{CaseID: other, CaseType: l.CaseType, Status: l.Status, CustomerID: l.CustomerID, Reason: l.Reason})
	}
	return out, nil
}

// POST /cases/{id}/account-actions: propose an action from the case. A refusal (an opposite
// action already open) commits its links and audit, then answers 409.
func (s *Server) proposeAction(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var proposal actions.Proposal
	if err := decodeJSON(r, &proposal); err != nil {
		return err
	}
	proposal.FromCaseID = id
	var result actions.Proposed
	err = s.inTx(r, func(q *db.Queries) error {
		result, err = s.actionsEnv(r, q, caller).Propose(r.Context(), proposal)
		return err
	})
	if err != nil {
		return err
	}
	status := http.StatusCreated
	switch result.Outcome {
	case "refused":
		status = http.StatusConflict
	case "already_proposed":
		status = http.StatusOK
	}
	writeJSON(w, status, result)
	return nil
}

// GET /account-actions?state=open|closed
func (s *Server) listActions(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	statuses := []string{"proposed", "claimed", "approved"}
	switch r.URL.Query().Get("state") {
	case "", "open":
	case "closed":
		statuses = []string{"applied", "rejected", "withdrawn"}
	case "all":
		statuses = []string{"proposed", "claimed", "approved", "applied", "rejected", "withdrawn"}
	default:
		return domain.Invalid(domain.Problem{Field: "state", Code: "invalid_state", Message: "open, closed or all."})
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return actions.List(r.Context(), q, statuses)
	})
}

func (s *Server) getAction(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.actionPage(r, q, caller, id)
	})
}

func (s *Server) claimAction(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if _, err := s.actionsEnv(r, q, caller).Claim(r.Context(), id); err != nil {
			return nil, err
		}
		return s.actionPage(r, q, caller, id)
	})
}

// POST /account-actions/{id}/decision. The write-back is sent after this commits: the worker
// is nudged only once the approval is durable.
func (s *Server) decideAction(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var decision actions.Decision
	if err := decodeJSON(r, &decision); err != nil {
		return err
	}
	var page *actionPage
	err = s.inTx(r, func(q *db.Queries) error {
		if _, err := s.actionsEnv(r, q, caller).Decide(r.Context(), id, decision); err != nil {
			return err
		}
		page, err = s.actionPage(r, q, caller, id)
		return err
	})
	if err != nil {
		return err
	}
	s.writeBacks.Kick()
	writeJSON(w, http.StatusOK, page)
	return nil
}

type noteBody struct {
	Note string `json:"note"`
}

// POST /account-actions/{id}/confirm: manual mode, a person applied it in the admin.
func (s *Server) confirmAction(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body noteBody
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if err := s.actionsEnv(r, q, caller).ConfirmManually(r.Context(), id, body.Note); err != nil {
			return nil, err
		}
		return s.actionPage(r, q, caller, id)
	})
}

// failurePage is a "write-back failed" case: the case, the action it is about, and its links.
type failurePage struct {
	Case     cases.Case            `json:"case"`
	ActionID *uuid.UUID            `json:"action_id"`
	Action   *actions.Detail       `json:"action"`
	Why      *string               `json:"why"`
	Outcomes []string              `json:"outcomes"`
	Audit    []processor.CaseEvent `json:"audit"`
}

func (s *Server) failurePage(r *http.Request, q *db.Queries, caller auth.Caller, id uuid.UUID) (*failurePage, error) {
	c, err := store.Optional(q.GetCase(r.Context(), id))
	if err != nil {
		return nil, err
	}
	if c == nil || c.CaseType != "write_back_failed" {
		return nil, cases.NotYours()
	}
	page := &failurePage{Case: cases.View(*c), Outcomes: actions.FixOutcomes, Audit: []processor.CaseEvent{}}
	linked, err := q.LinkedCaseIDs(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if len(linked) > 0 {
		page.ActionID = &linked[0]
		if page.Action, err = s.actionsEnv(r, q, caller).Detailed(r.Context(), linked[0]); err != nil {
			return nil, err
		}
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	if err != nil {
		return nil, err
	}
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
	return page, nil
}

func (s *Server) getFailure(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) { return s.failurePage(r, q, caller, id) })
}

func (s *Server) claimFailure(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		page, err := s.failurePage(r, q, caller, id) // Not-found for anything but a failed write-back.
		if err != nil {
			return nil, err
		}
		if _, err := cases.Claim(r.Context(), q, page.Case.ID, actor(r, caller), s.now()); err != nil {
			return nil, err
		}
		return s.failurePage(r, q, caller, id)
	})
}

func (s *Server) resolveFailure(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var fix actions.Fix
	if err := decodeJSON(r, &fix); err != nil {
		return err
	}
	var page *failurePage
	err = s.inTx(r, func(q *db.Queries) error {
		if _, err := s.actionsEnv(r, q, caller).ResolveFailure(r.Context(), id, fix); err != nil {
			return err
		}
		page, err = s.failurePage(r, q, caller, id)
		return err
	})
	if err != nil {
		return err
	}
	s.writeBacks.Kick() // A retry is due now.
	writeJSON(w, http.StatusOK, page)
	return nil
}

// GET /account-findings: what reconcile found between our approvals and the operator's admin.
func (s *Server) listAccountFindings(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		findings, err := actions.Findings(r.Context(), q)
		if err != nil {
			return nil, err
		}
		health, err := actions.Health(r.Context(), q, s.now())
		adapter, mode := "none", "api"
		if s.admin != nil {
			adapter, mode = s.admin.Name(), s.admin.Mode()
		}
		return map[string]any{"findings": findings, "write_backs": health, "adapter": adapter, "mode": mode}, err
	})
}
