package httpapi

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// exportPage is the most events one export request returns.
const exportPage = 5000

// exportAudit streams the audit history as JSON lines, oldest first, exactly as the hash chain
// hashes each event, so an auditor can check a copy against the checkpoints. after_id pages it.
func (s *Server) exportAudit(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	after := int64(0)
	if raw := r.URL.Query().Get("after_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return domain.Invalid(domain.Problem{Field: "after_id", Code: "invalid_after_id", Message: "The last event ID of the previous page."})
		}
		after = v
	}
	// Events carry the database's own time, so the cut-off is the database's clock too. A
	// transaction still open can commit a lower ID moments later; the checkpoints catch that.
	var before time.Time
	if err := s.pool.QueryRow(r.Context(), `SELECT clock_timestamp()`).Scan(&before); err != nil {
		return err
	}
	var rows []db.AuditEventsToExportRow
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		rows, err = q.AuditEventsToExport(r.Context(), db.AuditEventsToExportParams{AfterID: after, Before: before, MaxEvents: exportPage})
		return err
	})
	if err != nil {
		return err
	}
	// Who took a copy is itself on record (in the logs; the audit table holds case events).
	slog.Info("audit history exported", "by", caller.UserID, "after_id", after, "events", len(rows), "trace_id", traceIDFrom(r.Context()))
	w.Header().Set("Content-Type", "application/x-ndjson")
	if len(rows) == exportPage {
		w.Header().Set("X-Next-After-Id", strconv.FormatInt(rows[len(rows)-1].ID, 10))
	}
	w.WriteHeader(http.StatusOK)
	for _, row := range rows {
		_, _ = w.Write([]byte(row.Canonical))
		_, _ = w.Write([]byte("\n"))
	}
	return nil
}

// auditCheckpoint is one exported segment of the hash chain: its range and its hash.
type auditCheckpoint struct {
	Segment      string    `json:"segment"`
	FirstEventID int64     `json:"first_event_id"`
	LastEventID  int64     `json:"last_event_id"`
	Events       int32     `json:"events"`
	PrevHash     string    `json:"prev_hash"`
	Hash         string    `json:"hash"`
	ExportedAt   time.Time `json:"exported_at"`
}

type auditCheckpoints struct {
	Checkpoints []auditCheckpoint `json:"checkpoints"`
}

func (s *Server) listAuditCheckpoints(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		rows, err := q.ListAuditExports(r.Context())
		out := make([]auditCheckpoint, 0, len(rows))
		for _, e := range rows {
			out = append(out, auditCheckpoint{e.Segment, e.FirstEventID, e.LastEventID, e.Events, e.PrevHash, e.Hash, e.ExportedAt})
		}
		return auditCheckpoints{Checkpoints: out}, err
	})
}
