// Package alerts turns alerts from the operator's systems, processors and Slack into cases:
// deduplicated by source and source ID, identical bursts grouped into one case with a count,
// ranked by a severity from the alert policy, and closed only by a person's recorded outcome.
package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

type Severity string

const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
)

// Severities in queue order: most urgent first.
var Severities = []Severity{Critical, High, Medium, Low}

func rank(s Severity) int { return slices.Index(Severities, s) }

const (
	// KindUnrecognised is the procedure for any kind the policy doesn't know, and KindUnparsed
	// for a Slack message no channel pattern could read. Both are always high: unknown means stop.
	KindUnrecognised = "unrecognised_kind"
	KindUnparsed     = "unparsed_alert"
	UnknownSeverity  = High
)

// builtInSeverities is version 0: the kinds the original requirements name, and two more operators raise.
var builtInSeverities = map[string]Severity{
	"prohibited_service": Critical,
	"self_exclusion":     Critical,
	"kyc_mismatch":       High,
	"account_closure":    High,
	"geolocation":        Medium,
	"failed_redemption":  Medium,
	"velocity":           Low,
}

var builtInSLAs = map[Severity]int{Critical: 30, High: 120, Medium: 480, Low: 1440}

// Policy is an alert policy version: each known kind's severity and each severity's SLA.
type Policy struct {
	Version     int32               `json:"version"`
	BuiltIn     bool                `json:"built_in"`
	Severities  map[string]Severity `json:"severities"`
	SLAMinutes  map[Severity]int    `json:"sla_minutes"`
	Note        *string             `json:"note"`
	PublishedBy *string             `json:"published_by"`
	PublishedAt *time.Time          `json:"published_at"`
}

func builtIn() Policy {
	return Policy{BuiltIn: true, Severities: maps.Clone(builtInSeverities), SLAMinutes: maps.Clone(builtInSLAs)}
}

// SeverityOf is a kind's severity under this policy, and whether the kind is known. An unknown
// kind is high, whatever the policy says.
func (p Policy) SeverityOf(kind string) (Severity, bool) {
	if s, ok := p.Severities[kind]; ok {
		return s, true
	}
	return UnknownSeverity, false
}

// SLA is how long a case of this severity may wait for a person.
func (p Policy) SLA(s Severity) time.Duration {
	return time.Duration(p.SLAMinutes[s]) * time.Minute
}

func policyOf(row db.AlertPolicyVersion) (Policy, error) {
	p := Policy{Version: row.Version, Note: &row.Note, PublishedBy: &row.PublishedBy, PublishedAt: &row.PublishedAt}
	if err := json.Unmarshal(row.Severities, &p.Severities); err != nil {
		return Policy{}, fmt.Errorf("read alert policy v%d severities: %w", row.Version, err)
	}
	if err := json.Unmarshal(row.SlaMinutes, &p.SLAMinutes); err != nil {
		return Policy{}, fmt.Errorf("read alert policy v%d SLAs: %w", row.Version, err)
	}
	return p, nil
}

// Current is the newest published policy, or the built-in one.
func Current(ctx context.Context, q *db.Queries) (Policy, error) {
	row, err := store.Optional(q.LatestAlertPolicy(ctx))
	if err != nil || row == nil {
		return builtIn(), err
	}
	return policyOf(*row)
}

// History is every published version, newest first, then the built-in one.
func History(ctx context.Context, q *db.Queries) ([]Policy, error) {
	rows, err := q.ListAlertPolicies(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Policy, 0, len(rows)+1)
	for _, row := range rows {
		p, err := policyOf(row)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return append(out, builtIn()), nil
}

// PolicyChange is a publish: the whole severity map and SLA set, based on the version the
// publisher was looking at.
type PolicyChange struct {
	BasedOnVersion *int32              `json:"based_on_version"`
	Severities     map[string]Severity `json:"severities"`
	SLAMinutes     map[Severity]int    `json:"sla_minutes"`
	Note           string              `json:"note"`
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

func (c PolicyChange) problems(current Policy) []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if c.BasedOnVersion == nil {
		add("based_on_version", "required", "Say which version you were looking at.")
	}
	if strings.TrimSpace(c.Note) == "" || len(c.Note) > 2000 {
		add("note", "note_required", "Say why, in up to 2,000 characters.")
	}
	for kind, severity := range c.Severities {
		switch {
		case kind == KindUnrecognised || kind == KindUnparsed:
			add("severities."+kind, "fixed_severity", "Unknown and unparsed alerts are always high.")
		case !kindPattern.MatchString(kind):
			add("severities."+kind, "invalid_kind", "A kind is lowercase letters, digits and underscores.")
		case rank(severity) < 0:
			add("severities."+kind, "invalid_severity", "One of critical, high, medium or low.")
		}
	}
	// A kind can't be dropped: an alert of it would silently change from its severity to "unknown".
	for kind := range current.Severities {
		if _, ok := c.Severities[kind]; !ok {
			add("severities."+kind, "kind_removed", "A kind stays once added; change its severity instead.")
		}
	}
	for _, s := range Severities {
		minutes, ok := c.SLAMinutes[s]
		if !ok || minutes < 5 || minutes > 7*24*60 {
			add("sla_minutes."+string(s), "invalid_sla", "Between 5 minutes and 7 days.")
		}
	}
	for s := range c.SLAMinutes {
		if rank(s) < 0 {
			add("sla_minutes."+string(s), "invalid_severity", "One of critical, high, medium or low.")
		}
	}
	slices.SortFunc(problems, func(a, b domain.Problem) int { return strings.Compare(a.Field, b.Field) })
	return problems
}

// Publish records a new policy version, audited by its note and publisher. A stale base version
// is a conflict, so no one overwrites a change they never saw. New kinds become reason codes, so
// ops can write their procedure.
func (e Env) Publish(ctx context.Context, change PolicyChange) (Policy, error) {
	if err := e.Q.LockKey(ctx, "alert-policy"); err != nil {
		return Policy{}, err
	}
	current, err := Current(ctx, e.Q)
	if err != nil {
		return Policy{}, err
	}
	if problems := change.problems(current); len(problems) > 0 {
		return Policy{}, domain.Invalid(problems...)
	}
	if *change.BasedOnVersion != current.Version {
		return Policy{}, domain.Conflict(domain.Problem{Field: "based_on_version", Code: "stale_policy",
			Message: fmt.Sprintf("Version %d was published since you looked; re-read it first.", current.Version)})
	}
	severities, _ := json.Marshal(change.Severities)
	slas, _ := json.Marshal(change.SLAMinutes)
	row, err := e.Q.InsertAlertPolicy(ctx, db.InsertAlertPolicyParams{
		Version: current.Version + 1, Severities: severities, SlaMinutes: slas,
		Note: strings.TrimSpace(change.Note), PublishedBy: e.Actor.ID, PublishedAt: e.Now,
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Policy{}, domain.Conflict(domain.Problem{Field: "based_on_version", Code: "stale_policy",
			Message: "Another version was published at the same moment; re-read it first."})
	}
	if err != nil {
		return Policy{}, err
	}
	for kind := range change.Severities {
		if err := e.Q.InsertReasonCode(ctx, db.InsertReasonCodeParams{CaseType: "alert", ReasonCode: kind}); err != nil {
			return Policy{}, err
		}
	}
	return policyOf(row)
}
