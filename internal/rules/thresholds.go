// Package rules is what the risk lead controls without a code change: threshold versions and
// the written procedure for each reason code. Both are append-only; a change is a new version.
// Hard stops are not here: they live in the checks' code and no field can switch one off.
package rules

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
)

// Field is one threshold ops can set: its name in the API, its bounds, and where it lands in the
// checks' Policy. Durations are stored as whole units so no fraction is ever rounded.
type Field struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Group string `json:"group"`
	Unit  string `json:"unit"` // cents, percent, count, multiple, minutes, hours or days.
	Min   int64  `json:"min"`
	Max   int64  `json:"max"`
	get   func(investigation.Policy) int64
	set   func(*investigation.Policy, int64)
}

func duration(unit time.Duration, target func(*investigation.Policy) *time.Duration) (
	func(investigation.Policy) int64, func(*investigation.Policy, int64),
) {
	get := func(p investigation.Policy) int64 { return int64(*target(&p) / unit) }
	set := func(p *investigation.Policy, v int64) { *target(p) = time.Duration(v) * unit }
	return get, set
}

func number[T int | int64](target func(*investigation.Policy) *T) (
	func(investigation.Policy) int64, func(*investigation.Policy, int64),
) {
	get := func(p investigation.Policy) int64 { return int64(*target(&p)) }
	set := func(p *investigation.Policy, v int64) { *target(p) = T(v) }
	return get, set
}

func field(name, label, group, unit string, min, max int64,
	accessors func() (func(investigation.Policy) int64, func(*investigation.Policy, int64))) Field {
	get, set := accessors()
	return Field{Name: name, Label: label, Group: group, Unit: unit, Min: min, Max: max, get: get, set: set}
}

const day = 24 * time.Hour

// Fields is every threshold, in the order the settings page shows them. A publish must give all.
var Fields = []Field{
	field("large_withdrawal_cents", "Large-withdrawal limit", "Velocity", "cents", 100, 100_000_000_00,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int64 { return &p.LargeWithdrawalCents })
		}),
	field("rapid_window_hours", "Rapid-withdrawal window", "Velocity", "hours", 1, 720,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Hour, func(p *investigation.Policy) *time.Duration { return &p.RapidWindow })
		}),
	field("max_withdrawals_per_window", "Withdrawals allowed in that window", "Velocity", "count", 1, 100,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int { return &p.MaxWithdrawalsPerWindow })
		}),
	field("unusual_amount_multiple", "Unusual amount, as a multiple of the usual", "Velocity", "multiple", 2, 100,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int64 { return &p.UnusualAmountMultiple })
		}),
	field("min_history_for_typical_amount", "Past withdrawals needed to know the usual", "Velocity", "count", 1, 100,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int { return &p.MinHistoryForTypicalAmount })
		}),
	field("structuring_window_days", "Structuring window", "Structuring", "days", 1, 90,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(day, func(p *investigation.Policy) *time.Duration { return &p.StructuringWindow })
		}),
	field("structuring_floor_percent", "Counts as just under the limit from", "Structuring", "percent", 50, 99,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int64 { return &p.StructuringFloorPercent })
		}),
	field("structuring_count", "Withdrawals just under the limit to flag", "Structuring", "count", 2, 50,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int { return &p.StructuringCount })
		}),
	field("quick_turnaround_hours", "Deposit counts as recent for", "Deposit then withdraw", "hours", 1, 720,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Hour, func(p *investigation.Policy) *time.Duration { return &p.QuickTurnaround })
		}),
	field("min_turnover_percent", "Play needed on a recent deposit", "Deposit then withdraw", "percent", 1, 100,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return number(func(p *investigation.Policy) *int64 { return &p.MinTurnoverPercent })
		}),
	field("new_method_age_days", "Payout method counts as new for", "Payout destination", "days", 1, 365,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(day, func(p *investigation.Policy) *time.Duration { return &p.NewMethodAge })
		}),
	field("queue_overdue_after_minutes", "Unclaimed case is overdue after", "Operations", "minutes", 5, 10_080,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Minute, func(p *investigation.Policy) *time.Duration { return &p.QueueOverdueAfter })
		}),
	field("claim_stale_after_minutes", "Claimed case is stale after", "Operations", "minutes", 5, 10_080,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Minute, func(p *investigation.Policy) *time.Duration { return &p.ClaimStaleAfter })
		}),
	field("provider_ack_timeout_minutes", "Provider must acknowledge within", "Operations", "minutes", 1, 1_440,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Minute, func(p *investigation.Policy) *time.Duration { return &p.ProviderAckTimeout })
		}),
	field("provider_confirm_timeout_hours", "Provider must confirm within", "Operations", "hours", 1, 336,
		func() (func(investigation.Policy) int64, func(*investigation.Policy, int64)) {
			return duration(time.Hour, func(p *investigation.Policy) *time.Duration { return &p.ProviderConfirmTimeout })
		}),
}

// Thresholds is a threshold set as the API shows it: field name to whole-unit value.
type Thresholds map[string]int64

// ThresholdsOf reads a Policy back into API form.
func ThresholdsOf(p investigation.Policy) Thresholds {
	out := Thresholds{}
	for _, f := range Fields {
		out[f.Name] = f.get(p)
	}
	return out
}

// hardStopWords mark a field someone hoped would switch a hard stop off. Those stops are code.
var hardStopWords = []string{"kyc", "standing", "unknown", "unrecognized", "unrecognised", "chargeback",
	"charged_back", "hard_stop", "fraud", "suspended"}

// ParseThresholds checks a submitted set: every field present, a whole number within its bounds,
// and nothing else. Every problem is reported at once, each naming its field.
func ParseThresholds(raw map[string]json.RawMessage, version string) (investigation.Policy, error) {
	policy := investigation.Policy{Version: version}
	var problems []domain.Problem
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	slices.Sort(names) // Stable error order.
	for _, name := range names {
		if slices.ContainsFunc(Fields, func(f Field) bool { return f.Name == name }) {
			continue
		}
		problem := domain.Problem{
			Field: "thresholds." + name, Code: "unknown_threshold",
			Message: "There is no threshold called " + name + ".",
		}
		lowered := strings.ToLower(name)
		if slices.ContainsFunc(hardStopWords, func(w string) bool { return strings.Contains(lowered, w) }) {
			problem.Code = "hard_stop_not_configurable"
			problem.Message = "Hard stops (KYC, account standing, unknown states, chargebacks) are fixed in code and can't be configured."
		}
		problems = append(problems, problem)
	}
	for _, f := range Fields {
		value, present := raw[f.Name]
		if !present {
			problems = append(problems, domain.Problem{
				Field: "thresholds." + f.Name, Code: "threshold_required",
				Message: fmt.Sprintf("Give %s (%s).", f.Label, f.Unit),
			})
			continue
		}
		var number int64
		if err := json.Unmarshal(value, &number); err != nil {
			problems = append(problems, domain.Problem{
				Field: "thresholds." + f.Name, Code: "not_a_whole_number",
				Message: fmt.Sprintf("%s must be a whole number of %s.", f.Label, f.Unit),
			})
			continue
		}
		if number < f.Min || number > f.Max {
			problems = append(problems, domain.Problem{
				Field: "thresholds." + f.Name, Code: "out_of_range",
				Message: fmt.Sprintf("%s must be between %d and %d %s.", f.Label, f.Min, f.Max, f.Unit),
			})
			continue
		}
		f.set(&policy, number)
	}
	if len(problems) > 0 {
		return investigation.Policy{}, domain.Invalid(problems...)
	}
	return policy, nil
}

// decodeStored reads a published version's thresholds. A stored set that no longer parses (a
// field added in code since) fails closed: the case can't be investigated until someone looks.
func decodeStored(stored json.RawMessage, label string) (investigation.Policy, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(stored, &raw); err != nil {
		return investigation.Policy{}, fmt.Errorf("policy %s: %w", label, err)
	}
	policy, err := ParseThresholds(raw, label)
	if err != nil {
		return investigation.Policy{}, fmt.Errorf("policy %s no longer fits the checks: %w", label, err)
	}
	return policy, nil
}
