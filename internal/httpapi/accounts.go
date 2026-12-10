package httpapi

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"payoutreview/internal/accounts"
	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// authConfig tells the UI how people sign in: the demo's user switcher, or a password and code.
type authConfig struct {
	Mode string `json:"mode"` // "demo" or "password_mfa"
}

func (s *Server) authConfig(w http.ResponseWriter, r *http.Request) {
	mode := "password_mfa"
	if s.demoSignIn {
		mode = "demo"
	}
	writeJSON(w, http.StatusOK, authConfig{Mode: mode})
}

func (s *Server) accounts(q *db.Queries, actor string) accounts.Env {
	return accounts.Env{Q: q, Now: s.now(), TokenSecret: s.tokenSecret, Actor: actor}
}

// signIn commits a failed attempt (it counts towards the lock) and still answers 401.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	var body accounts.SignIn
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, r, err)
		return
	}
	var outcome accounts.Outcome
	var refused error
	err := store.InTx(r.Context(), s.pool, func(q *db.Queries) error {
		var err error
		outcome, err = s.accounts(q, body.UserID).Authenticate(r.Context(), body)
		var de *domain.Error
		if errors.As(err, &de) && de.Kind == domain.KindNotAuthenticated {
			refused, err = err, nil
		}
		return err
	})
	switch {
	case err != nil:
		writeError(w, r, err)
	case refused != nil:
		writeError(w, r, refused)
	default:
		writeJSON(w, http.StatusOK, outcome)
	}
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	if caller.Session == nil {
		w.WriteHeader(http.StatusNoContent) // A demo or service token: nothing to revoke.
		return nil
	}
	err := s.inTx(r, func(q *db.Queries) error { return s.accounts(q, caller.UserID).SignOut(r.Context(), *caller.Session) })
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

type me struct {
	UserID string      `json:"user_id"`
	Role   domain.Role `json:"role"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	writeJSON(w, http.StatusOK, me{UserID: caller.UserID, Role: caller.Role})
	return nil
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		rows, err := q.StaffAccounts(r.Context())
		return staffAccounts{Accounts: viewAccounts(rows)}, err
	})
}

type staffAccounts struct {
	Accounts []staffAccount `json:"accounts"`
}

type staffAccount struct {
	UserID      string      `json:"user_id"`
	Role        domain.Role `json:"role"`
	HasSignIn   bool        `json:"has_sign_in"`
	MFAEnrolled bool        `json:"mfa_enrolled"`
	Disabled    bool        `json:"disabled"`
	LockedUntil *string     `json:"locked_until"`
}

func viewAccounts(rows []db.StaffAccountsRow) []staffAccount {
	out := make([]staffAccount, 0, len(rows))
	for _, r := range rows {
		a := staffAccount{UserID: r.ID, Role: r.Role, HasSignIn: r.HasCredentials, MFAEnrolled: r.MfaEnrolled, Disabled: r.DisabledAt.Valid}
		if r.LockedUntil.Valid {
			t := r.LockedUntil.Time.UTC().Format("2006-01-02T15:04:05Z")
			a.LockedUntil = &t
		}
		out = append(out, a)
	}
	return out
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body accounts.NewAccount
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	err := s.inTx(r, func(q *db.Queries) error { return s.accounts(q, caller.UserID).Create(r.Context(), body) })
	if err == nil {
		w.WriteHeader(http.StatusCreated)
	}
	return err
}

func (s *Server) changeRole(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body accounts.RoleChange
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	err := s.inTx(r, func(q *db.Queries) error {
		return s.accounts(q, caller.UserID).ChangeRole(r.Context(), r.PathValue("id"), body)
	})
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (s *Server) disableAccount(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body noteBody
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	err := s.inTx(r, func(q *db.Queries) error {
		return s.accounts(q, caller.UserID).Disable(r.Context(), r.PathValue("id"), body.Note)
	})
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

type resetBody struct {
	Password string `json:"password"`
}

func (s *Server) resetAccount(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body resetBody
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	err := s.inTx(r, func(q *db.Queries) error {
		return s.accounts(q, caller.UserID).Reset(r.Context(), r.PathValue("id"), body.Password)
	})
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

// apiKeys is the key list: every key the operator's systems hold, never a secret.
type apiKeys struct {
	Keys []accounts.KeyInfo `json:"keys"`
}

// GET /admin/api-keys
func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		keys, err := accounts.Keys(r.Context(), q)
		return apiKeys{Keys: keys}, err
	})
}

// POST /admin/api-keys: a key for one of the operator's systems. The response is the only time
// the key is shown; it isn't logged.
func (s *Server) issueAPIKey(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body accounts.NewKey
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var issued accounts.IssuedKey
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		issued, err = s.accounts(q, caller.UserID).IssueKey(r.Context(), body)
		return err
	})
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, issued)
	return nil
}

// POST /admin/api-keys/{id}/revoke: the next request with the key is refused.
func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return domain.Invalid(domain.Problem{Field: "id", Code: "invalid_id", Message: "Use the key's ID."})
	}
	err = s.inTx(r, func(q *db.Queries) error {
		return s.accounts(q, caller.UserID).RevokeKey(r.Context(), id)
	})
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}
