package httpapi

import (
	"net/http"

	"github.com/google/uuid"

	"payoutreview/internal/agent"
	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// agentView is a case's suggestion, or null when the agent hasn't run on it.
type agentView struct {
	Suggestion *agent.Suggestion `json:"suggestion"`
	Model      string            `json:"model"` // The configured model: "simulated", a Claude model, or "none".
}

// mayRead applies the case page's own rules: a reviewer sees an unclaimed withdrawal's envelope
// only, and nobody else's claimed case.
func mayRead(q *db.Queries, r *http.Request, caller auth.Caller, id uuid.UUID) error {
	c, err := store.Optional(q.GetCase(r.Context(), id))
	if err != nil {
		return err
	}
	if c == nil {
		return cases.NotYours()
	}
	if caller.Role == domain.RoleReviewer && (c.AssigneeID == nil && c.CaseType == "withdrawal" || c.AssigneeID != nil && *c.AssigneeID != caller.UserID) {
		return cases.NotYours()
	}
	return nil
}

func (s *Server) getAgentSuggestion(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if err := mayRead(q, r, caller, id); err != nil {
			return nil, err
		}
		suggestion, err := agent.Suggest(r.Context(), q, id, s.now())
		return agentView{Suggestion: suggestion, Model: s.agent.ModelName()}, err
	})
}

// POST /cases/{id}/agent/run: a person re-runs the agent, e.g. on a stale suggestion. It waits
// at most the agent's deadline; the case itself never waits on it.
func (s *Server) runAgent(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	if s.agent == nil {
		return domain.Unavailable(domain.Problem{Field: "agent", Code: "no_agent", Message: "The agent worker isn't configured."})
	}
	err = s.inTx(r, func(q *db.Queries) error { return mayRead(q, r, caller, id) })
	if err != nil {
		return err
	}
	if _, err := s.agent.Run(r.Context(), id, caller.UserID); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		suggestion, err := agent.Suggest(r.Context(), q, id, s.now())
		return agentView{Suggestion: suggestion, Model: s.agent.ModelName()}, err
	})
}

func (s *Server) agentMetrics(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		var budget int64
		if s.agent != nil {
			budget = s.agent.BudgetMicroUSD
		}
		return agent.Measure(r.Context(), q, s.agent.ModelName(), budget, s.now())
	})
}
