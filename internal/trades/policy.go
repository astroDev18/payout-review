// Package trades reviews trading: trades arrive per event, deterministic checks run on each
// customer with new trades, and a failure opens a trade review case with its evidence. A
// reviewer decides it or escalates it to a named ops owner; "void promo" and "restrict" only
// propose account actions. An open review holds the customer's withdrawals.
package trades

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// Policy is every trade-check threshold ops can change. Version 0 is the built-in set.
type Policy struct {
	Version int32 `json:"version"`
	// How far back the checks look at a customer's trades (promo turnover always looks at the
	// whole promo).
	LookbackDays int64 `json:"lookback_days"`
	// Trade-through: both sides of one market within the window, the smaller side at least this
	// share of the larger. Offset stakes never count as promo turnover.
	TradeThroughWindowMinutes int64 `json:"trade_through_window_minutes"`
	TradeThroughOffsetPercent int64 `json:"trade_through_offset_percent"`
	// Opposing positions: linked customers on opposite sides of one market within the window,
	// each side at least this stake.
	OpposingWindowMinutes int64 `json:"opposing_window_minutes"`
	OpposingMinStakeCents int64 `json:"opposing_min_stake_cents"`
	// Stake size: a stake this many times the customer's median is unusual, once they have this
	// many earlier trades; before that, any stake above the new-customer limit is.
	StakeMultiple         int64 `json:"stake_multiple"`
	StakeMinHistory       int64 `json:"stake_min_history"`
	NewCustomerStakeCents int64 `json:"new_customer_stake_cents"`
	EscalationSLAHours    int64 `json:"escalation_sla_hours"`
}

// BuiltIn is version 0.
func BuiltIn() Policy {
	return Policy{
		Version: 0, LookbackDays: 90,
		TradeThroughWindowMinutes: 24 * 60, TradeThroughOffsetPercent: 50,
		OpposingWindowMinutes: 60, OpposingMinStakeCents: 50_00,
		StakeMultiple: 5, StakeMinHistory: 10, NewCustomerStakeCents: 1_000_00,
		EscalationSLAHours: 4,
	}
}

// Field is one threshold: its name, its words, and its bounds.
type Field struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Unit  string `json:"unit"`
	Min   int64  `json:"min"`
	Max   int64  `json:"max"`
	field func(*Policy) *int64
}

var Fields = []Field{
	{"lookback_days", "Look back at a customer's trades for", "days", 1, 730, func(p *Policy) *int64 { return &p.LookbackDays }},
	{"trade_through_window_minutes", "Both sides of a market count as trading through within", "minutes", 1, 10080, func(p *Policy) *int64 { return &p.TradeThroughWindowMinutes }},
	{"trade_through_offset_percent", "Trading through when the smaller side is at least", "percent", 1, 100, func(p *Policy) *int64 { return &p.TradeThroughOffsetPercent }},
	{"opposing_window_minutes", "Linked accounts' opposite positions count within", "minutes", 1, 10080, func(p *Policy) *int64 { return &p.OpposingWindowMinutes }},
	{"opposing_min_stake_cents", "Each opposite position at least", "cents", 1, 100_000_000_00, func(p *Policy) *int64 { return &p.OpposingMinStakeCents }},
	{"stake_multiple", "A stake is unusual at this multiple of the customer's median", "multiple", 2, 1000, func(p *Policy) *int64 { return &p.StakeMultiple }},
	{"stake_min_history", "Earlier trades needed to know the customer's median", "count", 1, 1000, func(p *Policy) *int64 { return &p.StakeMinHistory }},
	{"new_customer_stake_cents", "Before that, a stake is unusual above", "cents", 1, 100_000_000_00, func(p *Policy) *int64 { return &p.NewCustomerStakeCents }},
	{"escalation_sla_hours", "Ops owner answers an escalation within", "hours", 1, 720, func(p *Policy) *int64 { return &p.EscalationSLAHours }},
}

// Thresholds is a policy as the API reads and writes it: every field by name.
type Thresholds map[string]int64

func (p Policy) Thresholds() Thresholds {
	out := Thresholds{}
	for _, f := range Fields {
		out[f.Name] = *f.field(&p)
	}
	return out
}

// parse checks a full set: every field present, within its bounds, and nothing else.
func parse(t Thresholds, version int32) (Policy, []domain.Problem) {
	p := Policy{Version: version}
	var problems []domain.Problem
	names := make([]string, 0, len(t))
	for name := range t {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !slices.ContainsFunc(Fields, func(f Field) bool { return f.Name == name }) {
			problems = append(problems, domain.Problem{Field: "thresholds." + name, Code: "unknown_threshold", Message: "There is no threshold called " + name + "."})
		}
	}
	for _, f := range Fields {
		value, ok := t[f.Name]
		switch {
		case !ok:
			problems = append(problems, domain.Problem{Field: "thresholds." + f.Name, Code: "threshold_required", Message: fmt.Sprintf("Give %s (%s).", f.Label, f.Unit)})
		case value < f.Min || value > f.Max:
			problems = append(problems, domain.Problem{Field: "thresholds." + f.Name, Code: "out_of_range", Message: fmt.Sprintf("%s must be between %d and %d %s.", f.Label, f.Min, f.Max, f.Unit)})
		default:
			*f.field(&p) = value
		}
	}
	return p, problems
}

// Active is the latest published version, or the built-in set. A stored version that no longer
// parses (a threshold added in code since) fails closed: the checks don't run on a guess.
func Active(ctx context.Context, q *db.Queries) (Policy, error) {
	row, err := store.Optional(q.LatestTradePolicy(ctx))
	if err != nil || row == nil {
		return BuiltIn(), err
	}
	var t Thresholds
	if err := json.Unmarshal(row.Thresholds, &t); err != nil {
		return Policy{}, fmt.Errorf("trade policy v%d: %w", row.Version, err)
	}
	p, problems := parse(t, row.Version)
	if len(problems) > 0 {
		return Policy{}, fmt.Errorf("trade policy v%d no longer fits the checks: %w", row.Version, domain.Invalid(problems...))
	}
	return p, nil
}

// PolicyChange is a new version: every threshold, the version it was based on, and why.
type PolicyChange struct {
	BasedOnVersion *int32     `json:"based_on_version"`
	Thresholds     Thresholds `json:"thresholds"`
	Note           string     `json:"note"`
}

// PolicyVersion is a published version as the API shows it.
type PolicyVersion struct {
	Version     int32      `json:"version"`
	Thresholds  Thresholds `json:"thresholds"`
	Note        *string    `json:"note"`
	PublishedBy *string    `json:"published_by"`
	PublishedAt *time.Time `json:"published_at"`
}

// Publish adds a version. Only ops; refused when based on a version that's no longer current.
func Publish(ctx context.Context, q *db.Queries, actor string, role domain.Role, now time.Time, c PolicyChange) (PolicyVersion, error) {
	if role != domain.RoleOpsAdmin {
		return PolicyVersion{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_publish", Message: "Only ops publish trade rules."})
	}
	p, problems := parse(c.Thresholds, 0)
	note := strings.TrimSpace(c.Note)
	if note == "" || len(note) > 2000 {
		problems = append(problems, domain.Problem{Field: "note", Code: "note_required", Message: "Say why the rules changed, in up to 2,000 characters."})
	}
	if c.BasedOnVersion == nil {
		problems = append(problems, domain.Problem{Field: "based_on_version", Code: "based_on_required", Message: "Say which version this edits (0 for the built-in rules)."})
	}
	if len(problems) > 0 {
		return PolicyVersion{}, domain.Invalid(problems...)
	}
	if err := q.LockKey(ctx, "trade-policy"); err != nil {
		return PolicyVersion{}, err
	}
	current, err := Active(ctx, q)
	if err != nil {
		return PolicyVersion{}, err
	}
	if *c.BasedOnVersion != current.Version {
		return PolicyVersion{}, domain.Conflict(domain.Problem{Field: "based_on_version", Code: "stale_version",
			Message: fmt.Sprintf("Version %d is now current; reload and make your change on it.", current.Version)})
	}
	raw, _ := json.Marshal(p.Thresholds())
	row, err := q.InsertTradePolicy(ctx, db.InsertTradePolicyParams{
		Version: current.Version + 1, Thresholds: raw, Note: note, PublishedBy: actor, PublishedAt: now,
	})
	if err != nil {
		return PolicyVersion{}, err
	}
	return PolicyVersion{Version: row.Version, Thresholds: p.Thresholds(), Note: &row.Note, PublishedBy: &row.PublishedBy, PublishedAt: &row.PublishedAt}, nil
}

// History is every published version, newest first, then the built-in set.
func History(ctx context.Context, q *db.Queries) ([]PolicyVersion, error) {
	rows, err := q.ListTradePolicies(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PolicyVersion, 0, len(rows)+1)
	for _, row := range rows {
		var t Thresholds
		if err := json.Unmarshal(row.Thresholds, &t); err != nil {
			return nil, err
		}
		out = append(out, PolicyVersion{Version: row.Version, Thresholds: t, Note: &row.Note, PublishedBy: &row.PublishedBy, PublishedAt: &row.PublishedAt})
	}
	return append(out, PolicyVersion{Version: 0, Thresholds: BuiltIn().Thresholds()}), nil
}
