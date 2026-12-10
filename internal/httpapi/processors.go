package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/processor"
	"payoutreview/internal/store"
)

// processorKeys are the keys an adapter's signatures may use: more than one while a key rotates.
// An adapter with no keys of its own uses the provider secret.
func (s *Server) processorKeys(adapter string) [][]byte {
	if keys := s.adapterKeys[adapter]; len(keys) > 0 {
		return keys
	}
	return [][]byte{s.providerSecret}
}

func (s *Server) processorEnv(r *http.Request, q *db.Queries, actorID string) processor.Env {
	return processor.Env{
		Q: q, Now: s.now(), Actor: lifecycle.Actor{ID: actorID, TraceID: traceIDFrom(r.Context())},
		Policy: s.activePolicy(q), Narrator: s.narrator,
	}
}

func pathAdapter(r *http.Request) (processor.Adapter, error) {
	return processor.Lookup(r.PathValue("adapter"))
}

type processorEventsAck struct {
	Adapter string          `json:"adapter"`
	Results []processor.Ack `json:"results"`
}

// processorEvent takes one webhook from a processor, verified by that adapter's own signature
// scheme. Authenticated by signature, not a token: a processor is not a user.
func (s *Server) processorEvent(w http.ResponseWriter, r *http.Request) {
	adapter, err := pathAdapter(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		writeError(w, r, invalidBody(err))
		return
	}
	if err := adapter.Verify(r.Header, body, s.processorKeys(adapter.Info().Name), s.now()); err != nil {
		writeError(w, r, domain.NotAuthenticated(domain.Problem{
			Field: "signature", Code: "invalid_signature", Message: err.Error(),
		}))
		return
	}
	items, err := adapter.ParseWebhook(r.Header, body)
	if err != nil {
		writeError(w, r, err)
		return
	}
	ack := processorEventsAck{Adapter: adapter.Info().Name, Results: []processor.Ack{}}
	err = s.inTx(r, func(q *db.Queries) error {
		env := s.processorEnv(r, q, domain.ActorPaymentProvider)
		for _, item := range items {
			result, err := env.Receive(r.Context(), adapter, item, processor.Sighting{Source: "webhook", WebhookEventID: item.EventID})
			if err != nil {
				return err
			}
			ack.Results = append(ack.Results, result)
		}
		return nil
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	// 200 for every authentic event, refused ones included, so the processor stops retrying;
	// what was refused is on the record and in the cases it opened.
	writeJSON(w, http.StatusOK, ack)
}

type adapterView struct {
	processor.Info
	StatusMap processor.CurrentMap                     `json:"status_map"`
	Meanings  map[processor.Kind][]processor.Canonical `json:"meanings"`
}

func (s *Server) listProcessors(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		views := []adapterView{}
		for _, adapter := range processor.All() {
			current, err := processor.Current(r.Context(), q, adapter)
			if err != nil {
				return nil, err
			}
			views = append(views, adapterView{Info: adapter.Info(), StatusMap: current, Meanings: processor.Canonicals})
		}
		return map[string]any{"adapters": views}, nil
	})
}

type statusMapVersion struct {
	Version     int32               `json:"version"`
	Statuses    processor.StatusMap `json:"statuses"`
	Note        *string             `json:"note"`
	PublishedBy *string             `json:"published_by"`
	PublishedAt *string             `json:"published_at"`
}

func (s *Server) listStatusMaps(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	adapter, err := pathAdapter(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		rows, err := q.ListStatusMaps(r.Context(), adapter.Info().Name)
		if err != nil {
			return nil, err
		}
		versions := []statusMapVersion{}
		for _, row := range rows {
			var statuses processor.StatusMap
			if err := json.Unmarshal(row.Statuses, &statuses); err != nil {
				return nil, err
			}
			at := row.PublishedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
			versions = append(versions, statusMapVersion{Version: row.Version, Statuses: statuses,
				Note: &row.Note, PublishedBy: &row.PublishedBy, PublishedAt: &at})
		}
		versions = append(versions, statusMapVersion{Version: 0, Statuses: adapter.BuiltIn()})
		return map[string]any{"adapter": adapter.Info().Name, "versions": versions}, nil
	})
}

func (s *Server) publishStatusMap(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	adapter, err := pathAdapter(r)
	if err != nil {
		return err
	}
	var change processor.MapChange
	if err := decodeJSON(r, &change); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.processorEnv(r, q, caller.UserID).PublishStatusMap(r.Context(), adapter, change)
	})
}

// processorReport takes a processor's report as multipart "file", with the operator's tracker
// as an optional "tracker" part. Resending the same file applies nothing again.
func (s *Server) processorReport(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	adapter, err := pathAdapter(r)
	if err != nil {
		return err
	}
	parts, err := readUpload(w, r, []string{"file"}, []string{"tracker"})
	if err != nil {
		return err
	}
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		filename = "report.csv"
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return s.processorEnv(r, q, caller.UserID).Report(r.Context(), adapter, filename, parts["file"], parts["tracker"])
	})
}

// resolveCase closes a processor case its assignee has under review.
func (s *Server) resolveCase(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return invalidBody(err)
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		// Alert cases close as actioned or dismissed; processor cases by their own outcomes.
		if c, err := store.Optional(q.GetCase(r.Context(), id)); err != nil {
			return nil, err
		} else if c != nil && c.CaseType == "alert" {
			return s.resolveAlert(r, q, caller, id, body)
		}
		var resolution processor.Resolution
		if err := strictJSON(body, &resolution); err != nil {
			return nil, err
		}
		c, err := s.processorEnv(r, q, caller.UserID).Resolve(r.Context(), id, resolution)
		if err != nil {
			return nil, err
		}
		detail, err := s.processorDetail(r, q, c.ID)
		return caseDetail{Case: cases.View(c), Processor: detail}, err
	})
}

// processorDetail is what a processor case shows: its subject, links, facts, resolution and,
// for an unknown status, the evidence panel.
type processorDetail struct {
	Subject    processor.CaseSubject       `json:"subject"`
	Links      []caseLink                  `json:"links"`
	Facts      []processor.Fact            `json:"facts"`
	Resolution *processor.ResolutionRecord `json:"resolution"`
	Audit      []processor.CaseEvent       `json:"audit"`
	Evidence   *processor.Evidence         `json:"evidence"` // Unknown-status cases only: plain SQL, no model.
	Outcomes   []string                    `json:"outcomes"` // What a person may resolve it as.
}

type caseLink struct {
	CaseID     uuid.UUID `json:"case_id"`
	CaseType   string    `json:"case_type"`
	Status     string    `json:"status"`
	CustomerID *string   `json:"customer_id"`
	Reason     string    `json:"reason"`
}

func (s *Server) processorDetail(r *http.Request, q *db.Queries, id uuid.UUID) (*processorDetail, error) {
	ctx := r.Context()
	subject, err := store.Optional(q.GetProcessorCase(ctx, id))
	if err != nil || subject == nil {
		return nil, err
	}
	detail := processorDetail{Subject: processor.SubjectOf(*subject), Links: []caseLink{}, Facts: []processor.Fact{},
		Audit: []processor.CaseEvent{}, Outcomes: processor.OutcomesFor(subject.Kind)}
	links, err := q.ListCaseLinks(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		other := l.LinkedCaseID
		if other == id {
			other = l.CaseID
		}
		detail.Links = append(detail.Links, caseLink{CaseID: other, CaseType: l.CaseType, Status: l.Status, CustomerID: l.CustomerID, Reason: l.Reason})
	}
	var facts []db.ProcessorEvent
	if subject.DepositID != nil {
		if facts, err = q.ListDepositEvents(ctx, subject.DepositID); err != nil {
			return nil, err
		}
	} else if subject.OpenedByEvent != nil {
		fact, err := q.GetProcessorEvent(ctx, *subject.OpenedByEvent)
		if err != nil {
			return nil, err
		}
		facts = append(facts, fact)
	}
	for _, fact := range facts {
		detail.Facts = append(detail.Facts, processor.FactOf(fact))
	}
	resolution, err := store.Optional(q.GetCaseResolution(ctx, id))
	if err != nil {
		return nil, err
	}
	if resolution != nil {
		record := processor.ResolutionOf(*resolution)
		detail.Resolution = &record
	}
	audit, err := q.ListCaseAudit(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, event := range audit {
		detail.Audit = append(detail.Audit, processor.EventOf(event))
	}
	if subject.Kind == "status_unknown" && subject.RawStatus != nil {
		adapter, err := processor.Lookup(subject.Adapter)
		if err != nil {
			return nil, err
		}
		evidence, err := processor.BuildEvidence(ctx, q, adapter, *subject.RawStatus, id)
		if err != nil {
			return nil, err
		}
		detail.Evidence = &evidence
	}
	return &detail, nil
}

// statusSummary asks the model for a draft over the evidence. The draft is advice: nothing is
// stored, nothing is mapped, and the case and its hard stops are exactly as they were.
func (s *Server) statusSummary(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var evidence processor.Evidence
	err = s.inTx(r, func(q *db.Queries) error {
		detail, err := s.processorDetail(r, q, id)
		if err != nil {
			return err
		}
		if detail == nil || detail.Evidence == nil {
			return domain.Conflict(domain.Problem{Field: "id", Code: "not_a_status_case",
				Message: "Summaries are drafted for unknown-status cases only."})
		}
		evidence = *detail.Evidence
		return nil
	})
	if err != nil {
		return err
	}
	if s.summarizer == nil {
		writeJSON(w, http.StatusOK, map[string]any{"draft": nil, "notice": "No model is configured; the evidence above is the whole record."})
		return nil
	}
	draft, err := s.summarizer.Summarize(r.Context(), evidence)
	if err != nil {
		// An outage changes nothing about the case: the evidence and the block stand on their own.
		// The cause is logged for ops (provider errors never echo the key).
		slog.Warn("status summary failed", "case_id", id, "error", err)
		writeJSON(w, http.StatusOK, map[string]any{"draft": nil, "notice": "The model is unavailable; nothing about the case changed."})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"draft": processor.Checked(draft, evidence), "notice": nil})
	return nil
}
