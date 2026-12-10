package alerts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/recheck"
	"payoutreview/internal/store"
)

// Env is what intake and resolution need: the caller's transaction, clock and actor, and the
// withdrawal policy the re-checks run under.
type Env struct {
	Q        *db.Queries
	Now      time.Time
	Actor    lifecycle.Actor
	Policy   func(context.Context) (investigation.Policy, error)
	Narrator investigation.Narrator
}

func (e Env) recheck(ctx context.Context, customerID *string, trigger string) (int, error) {
	if customerID == nil {
		return 0, nil
	}
	return recheck.Customer(ctx, recheck.Env{Q: e.Q, Now: e.Now, Actor: e.Actor, Policy: e.Policy, Narrator: e.Narrator},
		*customerID, trigger)
}

// Alert is one alert as a source sends it. The same SourceID again is the same alert.
type Alert struct {
	Source     string         `json:"source"`      // Which system raised it: "sumsub", "geocomply", "back_office".
	SourceID   string         `json:"source_id"`   // The source's own ID for this alert.
	Kind       string         `json:"kind"`        // "kyc_mismatch", or any word: unknown kinds still open a case.
	CustomerID *string        `json:"customer_id"` // The operator's customer ID, if the alert is about one.
	Title      string         `json:"title"`       // One line a person reads.
	Details    map[string]any `json:"details"`     // Anything else the source sent, kept as sent.
	OccurredAt time.Time      `json:"occurred_at"`

	slackChannel string // Set by the Slack adapter: where the outcome is posted back.
	parsed       *bool  // false: a Slack message no pattern read.
}

var (
	sourcePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._-]{0,63}$`)
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._@/-]{0,199}$`)
	spaces        = regexp.MustCompile(`[\s-]+`)
)

// normalizeKind reads "KYC Mismatch" and "kyc-mismatch" as kyc_mismatch.
func normalizeKind(kind string) string {
	return spaces.ReplaceAllString(strings.ToLower(strings.TrimSpace(kind)), "_")
}

func (a Alert) problems(now time.Time) []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if !sourcePattern.MatchString(a.Source) {
		add("source", "invalid_source", "Letters, digits and :._- only, up to 64 characters.")
	}
	if !idPattern.MatchString(a.SourceID) {
		add("source_id", "invalid_source_id", "Letters, digits and :._@/- only, up to 200 characters.")
	}
	if kind := normalizeKind(a.Kind); kind == "" || len(kind) > 64 {
		add("kind", "invalid_kind", "Required, up to 64 characters.")
	}
	if a.CustomerID != nil && !idPattern.MatchString(*a.CustomerID) {
		add("customer_id", "invalid_customer_id", "The operator's customer ID, up to 64 characters.")
	}
	if strings.TrimSpace(a.Title) == "" || len(a.Title) > 2000 {
		add("title", "invalid_title", "Required, up to 2,000 characters.")
	}
	if a.OccurredAt.IsZero() {
		add("occurred_at", "required", "When the source raised it, in RFC 3339.")
	} else if a.OccurredAt.After(now.Add(5 * time.Minute)) {
		add("occurred_at", "in_the_future", "More than 5 minutes ahead of our clock.")
	}
	return problems
}

// body is what's stored and hashed: the alert as sent, minus nothing.
func (a Alert) body() (json.RawMessage, string) {
	raw, _ := json.Marshal(map[string]any{
		"kind": a.Kind, "customer_id": a.CustomerID, "title": a.Title, "details": a.Details,
		"occurred_at": a.OccurredAt.UTC().Format(time.RFC3339Nano),
	})
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

// fingerprint is what makes two alerts identical: the same source saying the same thing about
// the same customer. IDs and times are left out, so a burst of copies shares it.
func (a Alert) fingerprint() string {
	customer := ""
	if a.CustomerID != nil {
		customer = *a.CustomerID
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		a.Source, normalizeKind(a.Kind), customer, strings.Join(strings.Fields(strings.ToLower(a.Title)), " "),
	}, "\x1f")))
	return hex.EncodeToString(sum[:])
}

// Ack is what the source is told about one alert.
type Ack struct {
	CaseID     uuid.UUID `json:"case_id"`
	Outcome    string    `json:"outcome"` // opened, grouped, updated, reopened, duplicate
	Kind       string    `json:"kind"`
	Recognised bool      `json:"recognised"`
	Severity   Severity  `json:"severity"`
	Count      int64     `json:"count"` // Occurrences on the case, this one included.
	Rechecked  int       `json:"withdrawals_rechecked"`
}

var closed = map[string]bool{"actioned": true, "dismissed": true}

// Receive records one alert: a new case, an occurrence on the open case it repeats, an update
// to the alert it re-sends, or nothing at all for an exact resend.
func (e Env) Receive(ctx context.Context, a Alert) (Ack, error) {
	if problems := a.problems(e.Now); len(problems) > 0 {
		return Ack{}, domain.Invalid(problems...)
	}
	a.Kind = normalizeKind(a.Kind)
	if err := e.Q.LockKey(ctx, "alert|"+a.Source+"|"+a.SourceID); err != nil {
		return Ack{}, err
	}
	body, hash := a.body()
	key, err := store.Optional(e.Q.GetAlertKey(ctx, db.GetAlertKeyParams{Source: a.Source, SourceID: a.SourceID}))
	if err != nil {
		return Ack{}, err
	}
	if key != nil {
		return e.resent(ctx, a, key.CaseID, body, hash)
	}
	fingerprint := a.fingerprint()
	// Copies of one alert race for the same open case: one at a time.
	if err := e.Q.LockKey(ctx, "alert-fingerprint|"+fingerprint); err != nil {
		return Ack{}, err
	}
	open, err := store.Optional(e.Q.OpenAlertCaseByFingerprint(ctx, fingerprint))
	if err != nil {
		return Ack{}, err
	}
	if open != nil {
		return e.grouped(ctx, a, open.ID, body, hash)
	}
	return e.open(ctx, a, fingerprint, body, hash)
}

func (e Env) event(ctx context.Context, a Alert, caseID uuid.UUID, event string, body json.RawMessage, hash string) error {
	_, err := e.Q.InsertAlertEvent(ctx, db.InsertAlertEventParams{
		CaseID: caseID, Source: a.Source, SourceID: a.SourceID, Event: event, BodyHash: hash, Body: body,
		OccurredAt: a.OccurredAt, ReceivedAt: e.Now,
	})
	return err
}

func (e Env) ack(ctx context.Context, caseID uuid.UUID, outcome string, rechecked int) (Ack, error) {
	row, err := e.Q.GetAlertCase(ctx, caseID)
	if err != nil {
		return Ack{}, err
	}
	occurrences, err := e.Q.AlertOccurrences(ctx, caseID)
	if err != nil {
		return Ack{}, err
	}
	return Ack{
		CaseID: caseID, Outcome: outcome, Kind: row.AlertCase.Kind, Recognised: row.AlertCase.Recognised,
		Severity: Severity(row.AlertCase.Severity), Count: occurrences.Raised, Rechecked: rechecked,
	}, nil
}

// open starts a new case for an alert nobody has raised yet.
func (e Env) open(ctx context.Context, a Alert, fingerprint string, body json.RawMessage, hash string) (Ack, error) {
	policy, err := Current(ctx, e.Q)
	if err != nil {
		return Ack{}, err
	}
	severity, known := policy.SeverityOf(a.Kind)
	parsed := a.parsed == nil || *a.parsed
	if !parsed {
		severity, known = UnknownSeverity, false
	}
	var customerID *string
	if a.CustomerID != nil {
		customer, err := store.Optional(e.Q.GetCustomer(ctx, *a.CustomerID))
		if err != nil {
			return Ack{}, err
		}
		if customer != nil {
			customerID = &customer.ID
		}
	}
	id := uuid.New()
	err = e.Q.InsertCase(ctx, db.InsertCaseParams{
		ID: id, CaseType: "alert", CustomerID: customerID, Status: "open", CreatedBy: e.Actor.ID, OpenedAt: e.Now,
	})
	if err != nil {
		return Ack{}, err
	}
	var channel, ts *string
	if a.slackChannel != "" {
		channel, ts = &a.slackChannel, &a.SourceID
	}
	_, err = e.Q.InsertAlertCase(ctx, db.InsertAlertCaseParams{
		ID: id, Source: a.Source, Kind: a.Kind, Recognised: known, Parsed: parsed, Severity: string(severity),
		PolicyVersion: policy.Version, CustomerRef: a.CustomerID, Title: strings.TrimSpace(a.Title),
		Fingerprint: fingerprint, SlackChannel: channel, SlackTs: ts,
	})
	if err != nil {
		return Ack{}, err
	}
	if err := e.Q.InsertAlertKey(ctx, db.InsertAlertKeyParams{Source: a.Source, SourceID: a.SourceID, CaseID: id}); err != nil {
		return Ack{}, err
	}
	if err := e.event(ctx, a, id, "raised", body, hash); err != nil {
		return Ack{}, err
	}
	err = lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionOpened, map[string]any{
		"source": a.Source, "source_id": a.SourceID, "kind": a.Kind, "recognised": known, "parsed": parsed,
		"severity": severity, "alert_policy_version": policy.Version, "customer_ref": a.CustomerID,
	})
	if err != nil {
		return Ack{}, err
	}
	// An open alert holds the customer's withdrawals through the risk-alerts check.
	rechecked, err := e.recheck(ctx, customerID, fmt.Sprintf("alert:%s:opened:1", id))
	if err != nil {
		return Ack{}, err
	}
	return e.ack(ctx, id, "opened", rechecked)
}

// grouped records another copy of an alert on its open case: one case, a higher count.
func (e Env) grouped(ctx context.Context, a Alert, caseID uuid.UUID, body json.RawMessage, hash string) (Ack, error) {
	if err := e.Q.InsertAlertKey(ctx, db.InsertAlertKeyParams{Source: a.Source, SourceID: a.SourceID, CaseID: caseID}); err != nil {
		return Ack{}, err
	}
	if err := e.event(ctx, a, caseID, "raised", body, hash); err != nil {
		return Ack{}, err
	}
	return e.ack(ctx, caseID, "grouped", 0)
}

// resent handles an alert ID seen before: unchanged is a duplicate; changed is an update,
// which reopens the case if it was closed.
func (e Env) resent(ctx context.Context, a Alert, caseID uuid.UUID, body json.RawMessage, hash string) (Ack, error) {
	last, err := e.Q.LatestAlertEventForKey(ctx, db.LatestAlertEventForKeyParams{Source: a.Source, SourceID: a.SourceID})
	if err != nil {
		return Ack{}, err
	}
	if last.BodyHash == hash {
		return e.ack(ctx, caseID, "duplicate", 0)
	}
	if err := e.event(ctx, a, caseID, "updated", body, hash); err != nil {
		return Ack{}, err
	}
	err = lifecycle.Record(ctx, e.Q, caseID, e.Actor, domain.ActionAlertUpdated, map[string]any{
		"source": a.Source, "source_id": a.SourceID, "title": a.Title,
	})
	if err != nil {
		return Ack{}, err
	}
	reopened, rechecked, err := e.reopenIfClosed(ctx, caseID, "The source sent the alert again after the case was closed.")
	if err != nil {
		return Ack{}, err
	}
	if reopened {
		return e.ack(ctx, caseID, "reopened", rechecked)
	}
	return e.ack(ctx, caseID, "updated", 0)
}

// reopenIfClosed moves a closed alert case back to open as its next opening, audited, and
// re-checks the customer's withdrawals: the alert is open again, so it holds them again.
func (e Env) reopenIfClosed(ctx context.Context, caseID uuid.UUID, why string) (bool, int, error) {
	c, err := e.Q.GetCaseForUpdate(ctx, caseID)
	if err != nil {
		return false, 0, err
	}
	if !closed[c.Status] {
		return false, 0, nil
	}
	allowed, err := lifecycle.CanMove(ctx, e.Q, c.CaseType, c.Status, "open")
	if err != nil {
		return false, 0, err
	}
	if !allowed {
		return false, 0, fmt.Errorf("alert case %s: no reopen move from %s", c.ID, c.Status)
	}
	if err := e.Q.ReopenCase(ctx, db.ReopenCaseParams{ID: c.ID, Status: "open", StatusChangedAt: e.Now}); err != nil {
		return false, 0, err
	}
	err = lifecycle.Record(ctx, e.Q, c.ID, e.Actor, domain.ActionReopened, map[string]any{
		"from": c.Status, "to": "open", "opening": c.Opening + 1, "why": why,
	})
	if err != nil {
		return false, 0, err
	}
	rechecked, err := e.recheck(ctx, c.CustomerID, fmt.Sprintf("alert:%s:opened:%d", c.ID, c.Opening+1))
	return true, rechecked, err
}
