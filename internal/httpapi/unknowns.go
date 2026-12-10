package httpapi

import (
	"net/http"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/unknowns"
)

// unrecognizedCauses is the queue's grouping: each cause, investigated once.
type unrecognizedCauses struct {
	Causes []unknowns.Cause `json:"causes"`
}

func (s *Server) listUnrecognized(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		causes, err := unknowns.Causes(r.Context(), q)
		return unrecognizedCauses{Causes: causes}, err
	})
}

// unrecognizedEvidence is one case's unrecognised values, each with its cause.
type unrecognizedEvidence struct {
	Items []unknowns.Evidence `json:"items"`
}

func (s *Server) caseUnrecognized(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if err := mayRead(q, r, caller, id); err != nil {
			return nil, err
		}
		items, err := unknowns.ForCase(r.Context(), q, id)
		return unrecognizedEvidence{Items: items}, err
	})
}
