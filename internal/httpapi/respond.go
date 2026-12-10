package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"payoutreview/internal/domain"
)

const maxBodyBytes = 1 << 20

// errorBody is the one error shape: every problem, each with the field to fix.
type errorBody struct {
	Status  int              `json:"status"`
	TraceID uuid.UUID        `json:"trace_id"`
	Errors  []domain.Problem `json:"errors"`
}

var statusByKind = map[domain.ErrorKind]int{
	domain.KindInvalid:          http.StatusUnprocessableEntity,
	domain.KindNotAuthenticated: http.StatusUnauthorized,
	domain.KindForbidden:        http.StatusForbidden,
	domain.KindNotFound:         http.StatusNotFound,
	domain.KindConflict:         http.StatusConflict,
	domain.KindUnavailable:      http.StatusServiceUnavailable,
}

// PostgreSQL error codes our guards raise: a trigger's restrict_violation, or a unique key.
const (
	pgRestrictViolation = "23001"
	pgUniqueViolation   = "23505"
)

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("write response", "error", err)
	}
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	traceID := traceIDFrom(r.Context())
	var domainErr *domain.Error
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &domainErr):
		if domainErr.Kind == domain.KindNotAuthenticated {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		writeJSON(
			w,
			statusByKind[domainErr.Kind],
			errorBody{statusByKind[domainErr.Kind], traceID, domainErr.Problems},
		)
	case errors.As(err, &pgErr) && (pgErr.Code == pgRestrictViolation || pgErr.Code == pgUniqueViolation):
		// A database guard caught what the code should have: refuse, and log it loudly.
		slog.Error(
			"database guard refused a change",
			"trace_id",
			traceID,
			"code",
			pgErr.Code,
			"message",
			pgErr.Message,
		)
		problem := domain.Problem{
			Field:   "request",
			Code:    "refused_by_database",
			Message: "This change breaks a rule the database enforces.",
		}
		writeJSON(w, http.StatusConflict, errorBody{http.StatusConflict, traceID, []domain.Problem{problem}})
	default:
		slog.Error("unhandled error", "trace_id", traceID, "error", err)
		problem := domain.Problem{
			Field:   "request",
			Code:    "internal_error",
			Message: "Unexpected error. Quote X-Trace-Id to support.",
		}
		writeJSON(
			w,
			http.StatusInternalServerError,
			errorBody{http.StatusInternalServerError, traceID, []domain.Problem{problem}},
		)
	}
}

// decodeJSON reads a body strictly: unknown fields and trailing data are errors, so a typo in a
// field name is reported instead of silently ignored.
func decodeJSON(r *http.Request, into any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return invalidBody(err)
	}
	if decoder.More() {
		return invalidBody(errors.New("trailing data after the JSON object"))
	}
	return nil
}

func invalidBody(err error) error {
	return domain.Invalid(
		domain.Problem{
			Field:   "body",
			Code:    "invalid_json",
			Message: "The body is not valid JSON for this endpoint: " + err.Error(),
		},
	)
}

func pathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, domain.Invalid(
			domain.Problem{Field: "id", Code: "invalid_id", Message: "Use a withdrawal UUID."},
		)
	}
	return id, nil
}

func pathCaseID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, domain.Invalid(
			domain.Problem{Field: "id", Code: "invalid_id", Message: "Use a case UUID."},
		)
	}
	return id, nil
}

// page reads limit (1-100, default 50) and offset (0-10000, default 0).
func page(r *http.Request) (limit, offset int32, err error) {
	limit, err = intParam(r, "limit", 50, 1, 100)
	if err != nil {
		return 0, 0, err
	}
	offset, err = intParam(r, "offset", 0, 0, 10_000)
	return limit, offset, err
}

func intParam(r *http.Request, name string, fallback, low, high int32) (int32, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || int32(value) < low || int32(value) > high {
		return 0, domain.Invalid(domain.Problem{
			Field: name, Code: "invalid_" + name, Message: fmt.Sprintf("Use a whole number from %d to %d.", low, high),
		})
	}
	return int32(value), nil
}
