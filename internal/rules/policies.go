package rules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/store"
)

// CaseTypesWithChecks are the case types that have thresholds and reason codes today.
var CaseTypesWithChecks = []string{"withdrawal"}

// Autonomy is the ladder's levels 2 and 3 for one version. All off by default.
type Autonomy struct {
	AutoHold            bool    `json:"auto_hold"`
	AutoClear           bool    `json:"auto_clear"`
	AutoClearMaxCents   int64   `json:"auto_clear_max_cents"`
	AutoClearDailyCents int64   `json:"auto_clear_daily_cents"`
	Paused              bool    `json:"paused"`    // The kill switch.
	SignedBy            *string `json:"signed_by"` // Who signed it, for level 3.
}

// Change is one field that differs from the version before.
type Change struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// PolicyVersion is a threshold set as people see it. Version 0 is the built-in set from code,
// which applies until ops publishes the first version.
type PolicyVersion struct {
	ID          *int64     `json:"id"`
	CaseType    string     `json:"case_type"`
	Version     int32      `json:"version"`
	Label       string     `json:"label"`
	BuiltIn     bool       `json:"built_in"`
	Thresholds  Thresholds `json:"thresholds"`
	Autonomy    Autonomy   `json:"autonomy"`
	Note        *string    `json:"note"`
	PublishedBy *string    `json:"published_by"`
	PublishedAt *time.Time `json:"published_at"`
	Changes     []Change   `json:"changes"` // Against the version before; the audit of what changed.
}

// Active is the version in force, plus the Policy the checks run under.
type Active struct {
	Checks  investigation.Policy
	Version PolicyVersion
}

func builtInVersion(caseType string, builtIn investigation.Policy) PolicyVersion {
	return PolicyVersion{
		CaseType: caseType, Label: builtIn.Version, BuiltIn: true,
		Thresholds: ThresholdsOf(builtIn), Changes: []Change{},
	}
}

func versionOf(row db.PolicyVersion) (PolicyVersion, investigation.Policy, error) {
	checks, err := decodeStored(row.Thresholds, row.Label)
	if err != nil {
		return PolicyVersion{}, investigation.Policy{}, err
	}
	id, note, by, at := row.ID, row.Note, row.PublishedBy, row.PublishedAt
	return PolicyVersion{
		ID: &id, CaseType: row.CaseType, Version: row.Version, Label: row.Label,
		Thresholds: ThresholdsOf(checks),
		Autonomy: Autonomy{
			AutoHold: row.AutoHoldEnabled, AutoClear: row.AutoClearEnabled,
			AutoClearMaxCents: row.AutoClearMaxCents, AutoClearDailyCents: row.AutoClearDailyCents,
			Paused: row.AutomationPaused, SignedBy: row.SignedBy,
		},
		Note: &note, PublishedBy: &by, PublishedAt: &at, Changes: []Change{},
	}, checks, nil
}

// ActivePolicy is the newest published version for the case type, or the built-in one.
func ActivePolicy(ctx context.Context, q *db.Queries, caseType string, builtIn investigation.Policy) (Active, error) {
	row, err := store.Optional(q.LatestPolicyVersion(ctx, caseType))
	if err != nil {
		return Active{}, err
	}
	if row == nil {
		return Active{Checks: builtIn, Version: builtInVersion(caseType, builtIn)}, nil
	}
	version, checks, err := versionOf(*row)
	if err != nil {
		return Active{}, err
	}
	return Active{Checks: checks, Version: version}, nil
}

// History is every version, newest first, each with what it changed; the built-in set is last.
type History struct {
	CaseType string          `json:"case_type"`
	Active   PolicyVersion   `json:"active"`
	Versions []PolicyVersion `json:"versions"`
	Fields   []Field         `json:"fields"`
}

func PolicyHistory(ctx context.Context, q *db.Queries, caseType string, builtIn investigation.Policy) (History, error) {
	if err := checkCaseType(caseType); err != nil {
		return History{}, err
	}
	rows, err := q.ListPolicyVersions(ctx, db.ListPolicyVersionsParams{CaseType: caseType, Limit: 200})
	if err != nil {
		return History{}, err
	}
	versions := make([]PolicyVersion, 0, len(rows)+1)
	for _, row := range rows {
		version, _, err := versionOf(row)
		if err != nil {
			return History{}, err
		}
		versions = append(versions, version)
	}
	versions = append(versions, builtInVersion(caseType, builtIn))
	for i := 0; i+1 < len(versions); i++ {
		versions[i].Changes = diff(versions[i+1], versions[i])
	}
	return History{CaseType: caseType, Active: versions[0], Versions: versions, Fields: Fields}, nil
}

func diff(before, after PolicyVersion) []Change {
	changes := []Change{}
	for _, f := range Fields {
		if before.Thresholds[f.Name] != after.Thresholds[f.Name] {
			changes = append(changes, Change{f.Name, before.Thresholds[f.Name], after.Thresholds[f.Name]})
		}
	}
	add := func(name string, from, to any) {
		if from != to {
			changes = append(changes, Change{name, from, to})
		}
	}
	add("autonomy.auto_hold", before.Autonomy.AutoHold, after.Autonomy.AutoHold)
	add("autonomy.auto_clear", before.Autonomy.AutoClear, after.Autonomy.AutoClear)
	add("autonomy.auto_clear_max_cents", before.Autonomy.AutoClearMaxCents, after.Autonomy.AutoClearMaxCents)
	add("autonomy.auto_clear_daily_cents", before.Autonomy.AutoClearDailyCents, after.Autonomy.AutoClearDailyCents)
	add("autonomy.paused", before.Autonomy.Paused, after.Autonomy.Paused)
	return changes
}

// AutonomyRequest is what a publish asks for. Sign means "I, the publisher, sign this policy",
// which level 3 requires.
type AutonomyRequest struct {
	AutoHold            bool  `json:"auto_hold"`
	AutoClear           bool  `json:"auto_clear"`
	AutoClearMaxCents   int64 `json:"auto_clear_max_cents"`
	AutoClearDailyCents int64 `json:"auto_clear_daily_cents"`
	Paused              bool  `json:"paused"`
	Sign                bool  `json:"sign"`
}

type PublishPolicyRequest struct {
	CaseType string `json:"case_type"`
	// The version the publisher was looking at. If another publish landed since, this one is
	// refused, so no one overwrites a change they never saw.
	BasedOnVersion *int32                     `json:"based_on_version"`
	Note           string                     `json:"note"`
	Thresholds     map[string]json.RawMessage `json:"thresholds"`
	Autonomy       *AutonomyRequest           `json:"autonomy"`
}

// Candidate checks a request's thresholds and autonomy without publishing, for the preview.
func Candidate(request PublishPolicyRequest) (investigation.Policy, error) {
	checks, err := ParseThresholds(request.Thresholds, "proposed")
	if err != nil {
		return investigation.Policy{}, err
	}
	if request.Autonomy != nil {
		if err := checkAutonomy(*request.Autonomy); err != nil {
			return investigation.Policy{}, err
		}
	}
	return checks, nil
}

func checkAutonomy(a AutonomyRequest) error {
	var problems []domain.Problem
	if a.AutoClearMaxCents < 0 || a.AutoClearDailyCents < 0 {
		problems = append(problems, domain.Problem{
			Field: "autonomy", Code: "out_of_range", Message: "Caps can't be negative.",
		})
	}
	if a.AutoClear {
		if !a.Sign {
			problems = append(problems, domain.Problem{
				Field: "autonomy.sign", Code: "signer_required",
				Message: "Auto-clear needs a named signer: sign this version to turn it on.",
			})
		}
		if a.AutoClearMaxCents <= 0 {
			problems = append(problems, domain.Problem{
				Field: "autonomy.auto_clear_max_cents", Code: "cap_required",
				Message: "Auto-clear needs a per-case cap above zero.",
			})
		}
		if a.AutoClearDailyCents < a.AutoClearMaxCents {
			problems = append(problems, domain.Problem{
				Field: "autonomy.auto_clear_daily_cents", Code: "cap_required",
				Message: "The daily cap must be at least the per-case cap.",
			})
		}
	}
	if len(problems) > 0 {
		return domain.Invalid(problems...)
	}
	return nil
}

// PublishPolicy makes a new version current. Only ops, only with a note, only on top of the
// version the publisher saw, and only if something actually changed.
func PublishPolicy(ctx context.Context, q *db.Queries, publisher string, now time.Time,
	request PublishPolicyRequest, builtIn investigation.Policy) (PolicyVersion, error) {
	if err := checkCaseType(request.CaseType); err != nil {
		return PolicyVersion{}, err
	}
	note := strings.TrimSpace(request.Note)
	if note == "" {
		return PolicyVersion{}, domain.Invalid(domain.Problem{
			Field: "note", Code: "note_required", Message: "Say what changed and why.",
		})
	}
	if request.BasedOnVersion == nil {
		return PolicyVersion{}, domain.Invalid(domain.Problem{
			Field: "based_on_version", Code: "based_on_required",
			Message: "Give the version you started from (0 for the built-in set).",
		})
	}
	checks, err := Candidate(request)
	if err != nil {
		return PolicyVersion{}, err
	}
	autonomy := AutonomyRequest{}
	if request.Autonomy != nil {
		autonomy = *request.Autonomy
	}
	current, err := ActivePolicy(ctx, q, request.CaseType, builtIn)
	if err != nil {
		return PolicyVersion{}, err
	}
	if *request.BasedOnVersion != current.Version.Version {
		return PolicyVersion{}, stalePolicy(current.Version.Version)
	}
	var signer *string
	if autonomy.Sign {
		signer = &publisher
	}
	proposed := PolicyVersion{Thresholds: ThresholdsOf(checks), Autonomy: Autonomy{
		AutoHold: autonomy.AutoHold, AutoClear: autonomy.AutoClear,
		AutoClearMaxCents: autonomy.AutoClearMaxCents, AutoClearDailyCents: autonomy.AutoClearDailyCents,
		Paused: autonomy.Paused,
	}}
	if len(diff(current.Version, proposed)) == 0 {
		return PolicyVersion{}, domain.Invalid(domain.Problem{
			Field: "thresholds", Code: "no_change", Message: "Nothing differs from the current version.",
		})
	}
	stored, err := json.Marshal(proposed.Thresholds)
	if err != nil {
		return PolicyVersion{}, err
	}
	next := current.Version.Version + 1
	row, err := q.InsertPolicyVersion(ctx, db.InsertPolicyVersionParams{
		CaseType: request.CaseType, Version: next, Label: fmt.Sprintf("%s.v%d", request.CaseType, next),
		Thresholds: stored, AutoHoldEnabled: autonomy.AutoHold, AutoClearEnabled: autonomy.AutoClear,
		AutoClearMaxCents: autonomy.AutoClearMaxCents, AutoClearDailyCents: autonomy.AutoClearDailyCents,
		AutomationPaused: autonomy.Paused, SignedBy: signer, Note: note,
		PublishedBy: publisher, PublishedAt: now,
	})
	if isUniqueViolation(err) {
		return PolicyVersion{}, stalePolicy(next) // Someone else published this number first.
	}
	if err != nil {
		return PolicyVersion{}, fmt.Errorf("publish policy: %w", err)
	}
	version, _, err := versionOf(row)
	if err != nil {
		return PolicyVersion{}, err
	}
	version.Changes = diff(current.Version, version)
	return version, nil
}

func stalePolicy(current int32) error {
	return domain.Conflict(domain.Problem{
		Field: "based_on_version", Code: "stale_policy",
		Message: fmt.Sprintf("Version %d is now current. Reload it and make your change again.", current),
	})
}

func checkCaseType(caseType string) error {
	for _, known := range CaseTypesWithChecks {
		if caseType == known {
			return nil
		}
	}
	return domain.Invalid(domain.Problem{
		Field: "case_type", Code: "no_rules_for_case_type",
		Message: "Rules exist for withdrawal cases only so far.",
	})
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
