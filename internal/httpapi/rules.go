package httpapi

import (
	"context"
	"net/http"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
	"payoutreview/internal/shadow"
	"payoutreview/internal/store"
)

// previewWindow and previewLimit bound the "what would flip" preview: the last 30 days' cases,
// newest first, at most this many.
const (
	previewWindow = 30 * 24 * time.Hour
	previewLimit  = 500
)

// activePolicy loads the threshold version in force, inside the caller's transaction, so a
// check always runs under the version its recommendation names.
func (s *Server) activePolicy(q *db.Queries) func(context.Context) (investigation.Policy, error) {
	return func(ctx context.Context) (investigation.Policy, error) {
		active, err := rules.ActivePolicy(ctx, q, "withdrawal", s.policy)
		return active.Checks, err
	}
}

func caseTypeParam(r *http.Request) string {
	if caseType := r.URL.Query().Get("case_type"); caseType != "" {
		return caseType
	}
	return "withdrawal"
}

func (s *Server) listPolicies(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return rules.PolicyHistory(r.Context(), q, caseTypeParam(r), s.policy)
	})
}

func (s *Server) publishPolicy(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body rules.PublishPolicyRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var published rules.PolicyVersion
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		published, err = rules.PublishPolicy(r.Context(), q, caller.UserID, s.now(), body, s.policy)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, published)
	return nil
}

// previewPolicy shows how many recent cases a proposed threshold set would flip. It runs in a
// read-only transaction, so it can't write anything.
func (s *Server) previewPolicy(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	var body rules.PublishPolicyRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	candidate, err := rules.Candidate(body)
	if err != nil {
		return err
	}
	var comparison shadow.Comparison
	err = store.InReadOnlyTx(r.Context(), s.pool, func(q *db.Queries) error {
		current, err := s.activePolicy(q)(r.Context())
		if err != nil {
			return err
		}
		recent, err := q.RecentWithdrawalCases(r.Context(), db.RecentWithdrawalCasesParams{
			RequestedAt: s.now().Add(-previewWindow), Limit: previewLimit,
		})
		if err != nil {
			return err
		}
		comparison, err = shadow.Compare(r.Context(), q, recent, current, candidate, int(previewWindow.Hours()/24))
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, comparison)
	return nil
}

func (s *Server) procedureCoverage(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return rules.ProcedureCoverage(r.Context(), q, caseTypeParam(r))
	})
}

func (s *Server) procedureHistory(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return rules.ProcedureHistory(r.Context(), q, r.PathValue("case_type"), r.PathValue("reason_code"))
	})
}

func (s *Server) publishProcedure(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body rules.PublishProcedureRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var published rules.Procedure
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		published, err = rules.PublishProcedure(r.Context(), q, caller.UserID, s.now(), body)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, published)
	return nil
}

type sopRequest struct {
	Text string `json:"text"`
}

// suggestSOP maps SOP sections to reason codes. It reads and writes nothing in the database: a
// person publishes each procedure they confirm, through publishProcedure.
func (s *Server) suggestSOP(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	var body sopRequest
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	suggestions, err := rules.SuggestSOP(r.Context(), s.suggester, body.Text)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, suggestions)
	return nil
}

// reasonCatalog lists every reason code with its plain title, for the procedure editor.
func (s *Server) reasonCatalog(w http.ResponseWriter, _ *http.Request, _ auth.Caller) error {
	writeJSON(w, http.StatusOK, investigation.Catalog)
	return nil
}
