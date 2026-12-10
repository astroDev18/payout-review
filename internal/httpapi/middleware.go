package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"payoutreview/internal/accounts"
	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
)

const TraceHeader = "X-Trace-Id"

type traceKey struct{}

func traceIDFrom(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(traceKey{}).(uuid.UUID)
	return id
}

// traced gives every call a trace ID, echoed in X-Trace-Id and stored on each audit event it
// writes, and turns a panic into a 500 with that ID instead of a dropped connection.
func traced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceID := uuid.New()
		w.Header().Set(TraceHeader, traceID.String())
		w.Header().Set("Cache-Control", "no-store")
		r = r.WithContext(context.WithValue(r.Context(), traceKey{}, traceID))
		defer func() {
			if recovered := recover(); recovered != nil {
				writeError(w, r, fmt.Errorf("panic: %v", recovered))
			}
		}()
		slog.Info("call", "trace_id", traceID, "method", r.Method, "path", r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

// authedHandler is a handler that runs only for an authenticated caller with the permission.
type authedHandler func(w http.ResponseWriter, r *http.Request, caller auth.Caller) error

var invalidToken = domain.Problem{
	Field:   "Authorization",
	Code:    "invalid_token",
	Message: "Send a valid, unexpired Bearer token.",
}

func (s *Server) allow(permission auth.Permission, handle authedHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := s.authenticate(r)
		if err != nil {
			writeError(w, r, err)
			return
		}
		if !auth.Allows(caller.Role, permission) {
			writeError(w, r, domain.Forbidden(domain.Problem{
				Field: "Authorization", Code: "not_permitted", Message: fmt.Sprintf("Your role cannot %s.", permission),
			}))
			return
		}
		if err := handle(w, r, caller); err != nil {
			writeError(w, r, err)
		}
	})
}

// signedIn needs a valid token for a staff role, whatever the role: signing out, and asking who
// you are. Service identities (the platform, the agent) have nothing to sign out of.
func (s *Server) signedIn(handle authedHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := s.authenticate(r)
		if err == nil && !slices.Contains(accounts.StaffRoles, caller.Role) {
			err = domain.Forbidden(domain.Problem{Field: "Authorization", Code: "not_staff", Message: "Only staff sign in and out."})
		}
		if err == nil {
			err = handle(w, r, caller)
		}
		if err != nil {
			writeError(w, r, err)
		}
	})
}

func (s *Server) authenticate(r *http.Request) (auth.Caller, error) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || token == "" {
		return auth.Caller{}, domain.NotAuthenticated(invalidToken)
	}
	caller, err := auth.Authenticate(r.Context(), db.New(s.pool), s.tokenSecret, token, s.now())
	if errors.Is(err, auth.ErrInvalidToken) {
		return auth.Caller{}, domain.NotAuthenticated(invalidToken)
	}
	return caller, err
}

// actor is the caller as recorded on audit events, with this call's trace ID.
func actor(r *http.Request, caller auth.Caller) lifecycle.Actor {
	return lifecycle.Actor{ID: caller.UserID, TraceID: traceIDFrom(r.Context())}
}
