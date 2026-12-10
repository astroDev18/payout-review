package demo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/alerts"
)

// alertRoutes play the operator's alerting systems and a simulated Slack workspace: each
// request is signed as the real sender would sign it and replayed into the API, so the demo
// goes through the same verification, dedup and grouping as production.
func (o Options) alertRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /demo/alerts", o.playAlert)
	if o.Slack == nil {
		return
	}
	mux.HandleFunc("POST /demo/slack/messages", o.playSlack)
	mux.HandleFunc("GET /demo/slack", func(w http.ResponseWriter, _ *http.Request) {
		replies := o.Slack.Posts()
		if replies == nil {
			replies = []alerts.SimulatedPost{} // An empty list, not null, for the console.
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"down": o.Slack.Down(), "replies": replies, "channels": alerts.DemoChannels,
		})
	})
	mux.HandleFunc("POST /demo/slack/down", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Down bool `json:"down"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
			return
		}
		o.Slack.SetDown(body.Down)
		writeJSON(w, http.StatusOK, map[string]bool{"down": o.Slack.Down()})
	})
}

// playedAlert is an alert as the console asks for it; repeat sends that many identical copies,
// each with its own source ID, to show burst grouping.
type playedAlert struct {
	alerts.Alert
	Repeat   int  `json:"repeat"`
	Unsigned bool `json:"unsigned"` // Send it without a signature, to see it refused and counted.
}

func (o Options) playAlert(w http.ResponseWriter, r *http.Request) {
	var played playedAlert
	if err := json.NewDecoder(r.Body).Decode(&played); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	copies := min(max(played.Repeat, 1), 200)
	key := o.ProviderSecret
	if len(o.AlertKeys) > 0 {
		key = o.AlertKeys[0]
	}
	results := make([]json.RawMessage, 0, copies)
	status := 0
	var first string
	for i := range copies {
		alert := played.Alert
		if alert.SourceID == "" || copies > 1 {
			alert.SourceID = "demo-" + uuid.NewString()[:8]
		}
		if alert.OccurredAt.IsZero() {
			alert.OccurredAt = time.Now().UTC()
		}
		body, _ := json.Marshal(alert)
		if i == 0 {
			first = string(body)
		}
		request := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "/alerts", bytes.NewReader(body))
		if !played.Unsigned {
			request.Header.Set(alerts.SignatureHeader, alerts.Sign(key, body, time.Now()))
		}
		recorded := httptest.NewRecorder()
		o.API.ServeHTTP(recorded, request)
		status = recorded.Code
		results = append(results, json.RawMessage(recorded.Body.Bytes()))
	}
	// The last answer carries the case's count after the whole burst.
	writeJSON(w, status, map[string]any{"sent": first, "copies": copies, "status": status, "response": results[len(results)-1]})
}

type playedSlack struct {
	Text   string `json:"text"`
	Edit   string `json:"edit_ts"`   // Edit this message ts to Text instead of posting.
	Delete string `json:"delete_ts"` // Delete this message ts.
}

var slackClock int64

// playSlack sends a message, an edit or a deletion in the demo channel as Slack's Events API
// would, signed with the workspace's signing secret.
func (o Options) playSlack(w http.ResponseWriter, r *http.Request) {
	var played playedSlack
	if err := json.NewDecoder(r.Body).Decode(&played); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	channel := alerts.DemoChannels[0].ID
	now := time.Now()
	slackClock = max(slackClock+1, now.UnixMicro())
	ts := fmt.Sprintf("%d.%06d", slackClock/1_000_000, slackClock%1_000_000)
	event := alerts.SlackMessage{Type: "message", Channel: channel, User: "U0DEMO", Text: played.Text, TS: ts}
	switch {
	case played.Delete != "":
		event = alerts.SlackMessage{Type: "message", Subtype: "message_deleted", Channel: channel, DeletedTS: played.Delete, TS: ts}
	case played.Edit != "":
		event = alerts.SlackMessage{Type: "message", Subtype: "message_changed", Channel: channel, TS: ts,
			Message: &alerts.SlackMessage{Type: "message", User: "U0DEMO", Text: played.Text, TS: played.Edit}}
	}
	body, _ := json.Marshal(alerts.SlackEnvelope{Type: "event_callback", EventID: "Ev" + strconv.FormatInt(slackClock, 36), Event: event})
	timestamp, signature := alerts.SignSlack(o.SlackSecret, body, now)
	request := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "/slack/events", bytes.NewReader(body))
	request.Header.Set("X-Slack-Request-Timestamp", timestamp)
	request.Header.Set("X-Slack-Signature", signature)
	recorded := httptest.NewRecorder()
	o.API.ServeHTTP(recorded, request)
	writeJSON(w, recorded.Code, map[string]any{
		"ts": ts, "sent": json.RawMessage(body), "status": recorded.Code, "response": json.RawMessage(recorded.Body.Bytes()),
	})
}
