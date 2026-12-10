package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"payoutreview/internal/alerts"
	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/processor"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
)

func (s *Server) alertsEnv(r *http.Request, q *db.Queries, actorID string) alerts.Env {
	return alerts.Env{
		Q: q, Now: s.now(), Actor: lifecycle.Actor{ID: actorID, TraceID: traceIDFrom(r.Context())},
		Policy: s.activePolicy(q), Narrator: s.narrator,
	}
}

// alertKeys are the keys an alert webhook may be signed with, newest first.
func (s *Server) alertKeys() [][]byte {
	if len(s.alertSecrets) > 0 {
		return s.alertSecrets
	}
	return [][]byte{s.providerSecret}
}

// refuse records a webhook refused before it became an alert, in its own transaction (the
// request's is rolled back), so the intake page counts it. Then it answers with the error.
func (s *Server) refuse(w http.ResponseWriter, r *http.Request, route, reason string, err error) {
	detail := err.Error()
	if len(detail) > 500 {
		detail = detail[:500]
	}
	logErr := store.InTx(context.WithoutCancel(r.Context()), s.pool, func(q *db.Queries) error {
		return q.InsertAlertRefusal(r.Context(), db.InsertAlertRefusalParams{Route: route, Reason: reason, Detail: detail, ReceivedAt: s.now()})
	})
	if logErr != nil {
		slog.Error("record alert refusal", "route", route, "err", logErr)
	}
	slog.Warn("alert refused", "route", route, "reason", reason, "detail", detail, "trace_id", traceIDFrom(r.Context()))
	writeError(w, r, err)
}

// POST /alerts: one alert from the operator's systems, signed. A new alert answers 201; a
// duplicate, a grouped copy, an update or a reopen answers 200 with what happened.
func (s *Server) receiveAlert(w http.ResponseWriter, r *http.Request) {
	const route = "POST /alerts"
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		s.refuse(w, r, route, "unreadable", invalidBody(err))
		return
	}
	if err := alerts.Verify(r.Header, body, s.alertKeys(), s.now()); err != nil {
		reason := "bad_signature"
		if r.Header.Get(alerts.SignatureHeader) == "" {
			reason = "unsigned"
		}
		s.refuse(w, r, route, reason, domain.NotAuthenticated(domain.Problem{Field: "signature", Code: "invalid_signature", Message: err.Error()}))
		return
	}
	var alert alerts.Alert
	if err := strictJSON(body, &alert); err != nil {
		s.refuse(w, r, route, "malformed", err)
		return
	}
	var ack alerts.Ack
	err = s.inTx(r, func(q *db.Queries) error {
		ack, err = s.alertsEnv(r, q, domain.ActorAlertIntake).Receive(r.Context(), alert)
		return err
	})
	if err != nil {
		var domainErr *domain.Error
		if errors.As(err, &domainErr) && domainErr.Kind == domain.KindInvalid {
			s.refuse(w, r, route, "malformed", err)
			return
		}
		writeError(w, r, err)
		return
	}
	status := http.StatusOK
	if ack.Outcome == "opened" {
		status = http.StatusCreated
	}
	writeJSON(w, status, ack)
}

// POST /slack/events: Slack's Events API, signed with the app's signing secret. Messages in a
// configured channel become alerts; edits and deletions are recorded, never deleting a case.
func (s *Server) slackEvent(w http.ResponseWriter, r *http.Request) {
	const route = "POST /slack/events"
	if len(s.slackSecrets) == 0 {
		writeError(w, r, domain.NotFound(domain.Problem{Field: "path", Code: "slack_not_configured", Message: "Slack intake isn't configured."}))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		s.refuse(w, r, route, "unreadable", invalidBody(err))
		return
	}
	if err := alerts.VerifySlack(r.Header, body, s.slackSecrets, s.now()); err != nil {
		s.refuse(w, r, route, "bad_signature", domain.NotAuthenticated(domain.Problem{Field: "signature", Code: "invalid_signature", Message: err.Error()}))
		return
	}
	var envelope alerts.SlackEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		s.refuse(w, r, route, "malformed", invalidBody(err))
		return
	}
	if envelope.Type == "url_verification" {
		writeJSON(w, http.StatusOK, map[string]string{"challenge": envelope.Challenge})
		return
	}
	if envelope.Type != "event_callback" {
		writeJSON(w, http.StatusOK, alerts.SlackAck{Outcome: "ignored", Why: "envelope type " + envelope.Type})
		return
	}
	var ack alerts.SlackAck
	err = s.inTx(r, func(q *db.Queries) error {
		ack, err = s.alertsEnv(r, q, domain.ActorAlertIntake).ReceiveSlack(r.Context(), s.slackChannels, envelope.Event)
		return err
	})
	if err != nil {
		var domainErr *domain.Error
		if errors.As(err, &domainErr) && domainErr.Kind == domain.KindInvalid {
			s.refuse(w, r, route, "malformed", err)
			return
		}
		writeError(w, r, err)
		return
	}
	// Slack retries anything but a 2xx, so every authentic event answers 200.
	writeJSON(w, http.StatusOK, ack)
}

// alertQueue is the triage queue and the policy it was sorted under.
type alertQueue struct {
	Items  []alerts.Item `json:"items"`
	Policy alerts.Policy `json:"policy"`
}

// GET /alerts?state=open|closed|all
func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	statuses := []string{"open", "triaging"}
	switch r.URL.Query().Get("state") {
	case "", "open":
	case "closed":
		statuses = []string{"actioned", "dismissed"}
	case "all":
		statuses = []string{"open", "triaging", "actioned", "dismissed"}
	default:
		return domain.Invalid(domain.Problem{Field: "state", Code: "invalid_state", Message: "open, closed or all."})
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		items, policy, err := alerts.Queue(r.Context(), q, statuses, s.now())
		if err != nil {
			return nil, err
		}
		// The facts for the rows a reviewer scans first, so near-identical titles read apart.
		for i := range items[:min(len(items), briefRows)] {
			if items[i].CustomerID == nil {
				continue
			}
			facts, err := alerts.Enrich(r.Context(), q, items[i].CustomerID)
			if err != nil {
				return nil, err
			}
			items[i].Facts = alerts.Brief(facts)
		}
		return alertQueue{Items: items, Policy: policy}, nil
	})
}

// briefRows is how many queue rows carry their customer's facts.
const briefRows = 100

// GET /alerts/intake: volume by kind, refusals and Slack lag, for the ops page.
func (s *Server) alertIntake(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return alerts.IntakeHealth(r.Context(), q, s.now(), len(s.slackSecrets) > 0)
	})
}

// alertPolicies is the severity policy in force and every published version.
type alertPolicies struct {
	Current alerts.Policy   `json:"current"`
	History []alerts.Policy `json:"history"`
	Kinds   []alertKindInfo `json:"kinds"`
}

type alertKindInfo struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

func (s *Server) listAlertPolicies(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		current, err := alerts.Current(r.Context(), q)
		if err != nil {
			return nil, err
		}
		history, err := alerts.History(r.Context(), q)
		kinds := []alertKindInfo{}
		for kind := range current.Severities {
			kinds = append(kinds, alertKindInfo{Kind: kind, Title: alerts.KindTitle(kind)})
		}
		sortKinds(kinds)
		return alertPolicies{Current: current, History: history, Kinds: kinds}, err
	})
}

// POST /alert-policies: ops publish severities and SLAs as a new, audited version.
func (s *Server) publishAlertPolicy(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var change alerts.PolicyChange
	if err := decodeJSON(r, &change); err != nil {
		return err
	}
	return s.respondStatus(w, r, http.StatusCreated, func(q *db.Queries) (any, error) {
		return s.alertsEnv(r, q, caller.UserID).Publish(r.Context(), change)
	})
}

// alertDetail is what an alert case shows: the alert, the facts computed about the customer,
// the procedure for its kind, and its audit trail.
type alertDetail struct {
	*alerts.Detail
	Procedure *rules.Procedure      `json:"procedure"` // For its kind; null until ops write one.
	Audit     []processor.CaseEvent `json:"audit"`
}

func (s *Server) alertDetail(r *http.Request, q *db.Queries, id uuid.UUID) (*alertDetail, error) {
	detail, err := alerts.Detailed(r.Context(), q, id, s.now())
	if err != nil || detail == nil {
		return nil, err
	}
	out := &alertDetail{Detail: detail, Audit: []processor.CaseEvent{}}
	procedures, err := rules.CurrentProcedures(r.Context(), q, "alert")
	if err != nil {
		return nil, err
	}
	if p, ok := procedures[detail.ReasonKey]; ok {
		out.Procedure = &p
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	if err != nil {
		return nil, err
	}
	for _, event := range audit {
		out.Audit = append(out.Audit, processor.EventOf(event))
	}
	return out, nil
}

// resolveAlert closes an alert case as its assignee: actioned or dismissed, with a note.
func (s *Server) resolveAlert(r *http.Request, q *db.Queries, caller auth.Caller, id uuid.UUID, body json.RawMessage) (any, error) {
	var resolution alerts.Resolution
	if err := strictJSON(body, &resolution); err != nil {
		return nil, err
	}
	c, err := s.alertsEnv(r, q, caller.UserID).Resolve(r.Context(), id, resolution)
	if err != nil {
		return nil, err
	}
	detail, err := s.alertDetail(r, q, id)
	return caseDetail{Case: cases.View(c), Alert: detail}, err
}

// strictJSON decodes a body already read, refusing unknown fields as decodeJSON does.
func strictJSON(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return invalidBody(err)
	}
	if decoder.More() {
		return invalidBody(errors.New("trailing data after the JSON object"))
	}
	return nil
}

// respondStatus is respond with another success status, such as 201 for a publish.
func (s *Server) respondStatus(w http.ResponseWriter, r *http.Request, status int, fn func(q *db.Queries) (any, error)) error {
	var result any
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		result, err = fn(q)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, status, result)
	return nil
}

func sortKinds(kinds []alertKindInfo) {
	slices.SortFunc(kinds, func(a, b alertKindInfo) int { return strings.Compare(a.Kind, b.Kind) })
}
