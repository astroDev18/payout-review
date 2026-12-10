package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
)

// Item is one alert case in the triage queue.
type Item struct {
	ID             uuid.UUID `json:"id"`
	Kind           string    `json:"kind"`
	KindTitle      string    `json:"kind_title"`
	Recognised     bool      `json:"recognised"`
	Parsed         bool      `json:"parsed"`
	Severity       Severity  `json:"severity"`        // Under the current policy: what the queue sorts by.
	OpenedSeverity Severity  `json:"opened_severity"` // What it was given when it opened.
	Source         string    `json:"source"`
	CustomerRef    *string   `json:"customer_ref"` // As the source sent it.
	CustomerID     *string   `json:"customer_id"`  // Set once that customer is on file.
	Title          string    `json:"title"`
	Count          int64     `json:"count"`
	Status         string    `json:"status"`
	AssigneeID     *string   `json:"assignee_id"`
	OpenedAt       time.Time `json:"opened_at"`
	LastSeen       time.Time `json:"last_seen"`
	DueAt          time.Time `json:"due_at"`
	Overdue        bool      `json:"overdue"`
	Opening        int32     `json:"opening"`
	// What we know about the customer at a glance, so near-identical rows read apart. Filled for
	// the rows a reviewer sees first; null otherwise.
	Facts *Facts `json:"facts"`
}

// Facts is the enrichment in brief: the same facts as the case page, never recomputed apart.
type Facts struct {
	AccountsAtAddress *int64 `json:"accounts_at_address"` // Null: not available.
	MultipleAccounts  string `json:"multiple_accounts"`   // yes, no or not_available
	NameOnPayment     string `json:"name_on_payment"`     // match, mismatch or not_available
}

// Brief is the enrichment as a queue row shows it.
func Brief(e Enrichment) *Facts {
	return &Facts{AccountsAtAddress: e.SharedAddress.Accounts, MultipleAccounts: e.MultipleAccounts.Answer, NameOnPayment: e.NameOnPayment.Answer}
}

// ReasonKey is the procedure an alert case shows: its kind, or the unknown/unparsed one.
func ReasonKey(a db.AlertCase) string {
	switch {
	case !a.Parsed:
		return KindUnparsed
	case !a.Recognised:
		return KindUnrecognised
	}
	return a.Kind
}

func item(a db.AlertCase, c db.Case, count int64, lastSeen time.Time, p Policy, now time.Time) Item {
	severity := Severity(a.Severity)
	if a.Parsed {
		// The current policy decides the order, so a corrected severity re-sorts open cases.
		severity, _ = p.SeverityOf(a.Kind)
	}
	due := c.OpenedAt.Add(p.SLA(severity))
	return Item{
		ID: a.ID, Kind: a.Kind, KindTitle: KindTitle(ReasonKey(a)), Recognised: a.Recognised, Parsed: a.Parsed,
		Severity: severity, OpenedSeverity: Severity(a.Severity), Source: a.Source,
		CustomerRef: a.CustomerRef, CustomerID: c.CustomerID, Title: a.Title, Count: count,
		Status: c.Status, AssigneeID: c.AssigneeID, OpenedAt: c.OpenedAt, LastSeen: lastSeen,
		DueAt: due, Overdue: !closed[c.Status] && now.After(due), Opening: c.Opening,
	}
}

// Queue is the triage queue: most severe first, then oldest first.
func Queue(ctx context.Context, q *db.Queries, statuses []string, now time.Time) ([]Item, Policy, error) {
	p, err := Current(ctx, q)
	if err != nil {
		return nil, Policy{}, err
	}
	rows, err := q.ListAlertCases(ctx, db.ListAlertCasesParams{Statuses: statuses, MaxRows: 2000})
	if err != nil {
		return nil, Policy{}, err
	}
	items := make([]Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, item(row.AlertCase, row.Case, row.Raised, row.LastSeen, p, now))
	}
	slices.SortStableFunc(items, func(a, b Item) int {
		return cmp.Or(
			cmp.Compare(rank(a.Severity), rank(b.Severity)),
			a.OpenedAt.Compare(b.OpenedAt),
			cmp.Compare(a.ID.String(), b.ID.String()),
		)
	})
	return items, p, nil
}

// Intake is the alerts ops page: what's coming in, what was refused, and how far behind Slack is.
type Intake struct {
	Since    time.Time        `json:"since"`
	Volume   []VolumeRow      `json:"volume"`
	Refusals []RefusalRow     `json:"refusals"`
	Slack    SlackHealth      `json:"slack"`
	Open     map[Severity]int `json:"open_by_severity"`
	Overdue  int              `json:"overdue"`
}

type VolumeRow struct {
	Kind       string    `json:"kind"`
	KindTitle  string    `json:"kind_title"`
	Recognised bool      `json:"recognised"`
	Day        time.Time `json:"day"`
	Raised     int64     `json:"raised"`
}

type RefusalRow struct {
	Route   string    `json:"route"`
	Reason  string    `json:"reason"`
	Refused int64     `json:"refused"`
	LastAt  time.Time `json:"last_at"`
}

type SlackHealth struct {
	Configured  bool     `json:"configured"`
	Pending     int64    `json:"pending"`
	Sent        int64    `json:"sent"`
	LagSeconds  *float64 `json:"lag_seconds"` // How long the oldest unsent reply has waited.
	MaxAttempts int32    `json:"max_attempts"`
	LastError   *string  `json:"last_error"`
}

// IntakeHealth covers the last 7 days.
func IntakeHealth(ctx context.Context, q *db.Queries, now time.Time, slackConfigured bool) (Intake, error) {
	since := now.Add(-7 * 24 * time.Hour).Truncate(24 * time.Hour)
	out := Intake{Since: since, Volume: []VolumeRow{}, Refusals: []RefusalRow{}, Open: map[Severity]int{}}
	for _, s := range Severities {
		out.Open[s] = 0
	}
	volume, err := q.AlertVolumeByKind(ctx, since)
	if err != nil {
		return Intake{}, err
	}
	for _, v := range volume {
		title := KindTitle(v.Kind)
		if !v.Recognised {
			title = KindTitle(v.Kind) + " (unrecognised)"
		}
		out.Volume = append(out.Volume, VolumeRow{Kind: v.Kind, KindTitle: title, Recognised: v.Recognised, Day: v.Day, Raised: v.Raised})
	}
	refusals, err := q.AlertRefusalCounts(ctx, since)
	if err != nil {
		return Intake{}, err
	}
	for _, r := range refusals {
		out.Refusals = append(out.Refusals, RefusalRow{Route: r.Route, Reason: r.Reason, Refused: r.Refused, LastAt: r.LastAt})
	}
	health, err := q.SlackOutboxHealth(ctx)
	if err != nil {
		return Intake{}, err
	}
	out.Slack = SlackHealth{Configured: slackConfigured, Pending: health.Pending, Sent: health.Sent,
		MaxAttempts: health.MaxAttempts}
	if health.LastError != "" {
		out.Slack.LastError = &health.LastError
	}
	if health.Pending > 0 {
		lag := now.Sub(health.OldestPending).Seconds()
		out.Slack.LagSeconds = &lag
	}
	open, _, err := Queue(ctx, q, []string{"open", "triaging"}, now)
	if err != nil {
		return Intake{}, err
	}
	for _, i := range open {
		out.Open[i.Severity]++
		if i.Overdue {
			out.Overdue++
		}
	}
	return out, nil
}

// Detail is what an alert case shows beyond its envelope.
type Detail struct {
	Item       Item        `json:"item"`
	Events     []Event     `json:"events"`
	Enrichment Enrichment  `json:"enrichment"`
	Slack      []SlackPost `json:"slack_replies"`
	ReasonKey  string      `json:"reason_key"` // Which procedure applies.
	Outcomes   []string    `json:"outcomes"`
	Policy     int32       `json:"policy_version"` // The policy the case opened under.
}

type Event struct {
	ID         int64           `json:"id"`
	Event      string          `json:"event"` // raised, updated, edited, deleted
	SourceID   string          `json:"source_id"`
	Body       json.RawMessage `json:"body"`
	OccurredAt time.Time       `json:"occurred_at"`
	ReceivedAt time.Time       `json:"received_at"`
}

type SlackPost struct {
	Text          string     `json:"text"`
	CreatedAt     time.Time  `json:"created_at"`
	Attempts      int32      `json:"attempts"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
	LastError     *string    `json:"last_error"`
	SentAt        *time.Time `json:"sent_at"`
}

// Detailed loads one alert case's subject, events, enrichment and Slack replies.
func Detailed(ctx context.Context, q *db.Queries, id uuid.UUID, now time.Time) (*Detail, error) {
	row, err := q.GetAlertCase(ctx, id)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := Current(ctx, q)
	if err != nil {
		return nil, err
	}
	occurrences, err := q.AlertOccurrences(ctx, id)
	if err != nil {
		return nil, err
	}
	events, err := q.ListAlertEvents(ctx, id)
	if err != nil {
		return nil, err
	}
	lastSeen := row.Case.OpenedAt
	out := Detail{Events: []Event{}, Slack: []SlackPost{}, ReasonKey: ReasonKey(row.AlertCase),
		Outcomes: Outcomes, Policy: row.AlertCase.PolicyVersion}
	for _, e := range events {
		out.Events = append(out.Events, Event{ID: e.ID, Event: e.Event, SourceID: e.SourceID, Body: e.Body,
			OccurredAt: e.OccurredAt, ReceivedAt: e.ReceivedAt})
		if e.ReceivedAt.After(lastSeen) {
			lastSeen = e.ReceivedAt
		}
	}
	out.Item = item(row.AlertCase, row.Case, occurrences.Raised, lastSeen, p, now)
	if out.Enrichment, err = Enrich(ctx, q, row.Case.CustomerID); err != nil {
		return nil, err
	}
	posts, err := q.ListSlackPosts(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, post := range posts {
		sp := SlackPost{Text: post.Text, CreatedAt: post.CreatedAt, Attempts: post.Attempts,
			NextAttemptAt: post.NextAttemptAt, LastError: post.LastError}
		if post.SentAt.Valid {
			sentAt := post.SentAt.Time
			sp.SentAt = &sentAt
		}
		out.Slack = append(out.Slack, sp)
	}
	return &out, nil
}
