package rules

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"payoutreview/internal/alerts"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
)

// MaxProcedureField keeps each of the four lines short enough to be read on the desk.
const MaxProcedureField = 400

// Procedure is one version of what a reviewer does about one reason code.
type Procedure struct {
	ID           int64     `json:"id"`
	CaseType     string    `json:"case_type"`
	ReasonCode   string    `json:"reason_code"`
	Version      int32     `json:"version"`
	Verify       string    `json:"verify"`
	WhereToLook  string    `json:"where_to_look"`
	WhatToDo     string    `json:"what_to_do"`
	EscalateWhen string    `json:"escalate_when"`
	Note         string    `json:"note"`
	Source       string    `json:"source"`       // manual, or sop_suggestion.
	SuggestedBy  *string   `json:"suggested_by"` // The suggester behind an SOP mapping; the publisher confirmed it.
	SOPExcerpt   *string   `json:"sop_excerpt"`
	PublishedBy  string    `json:"published_by"`
	PublishedAt  time.Time `json:"published_at"`
}

func procedureOf(row db.ProcedureVersion) Procedure {
	return Procedure{
		ID: row.ID, CaseType: row.CaseType, ReasonCode: row.ReasonCode, Version: row.Version,
		Verify: row.Verify, WhereToLook: row.WhereToLook, WhatToDo: row.WhatToDo,
		EscalateWhen: row.EscalateWhen, Note: row.Note, Source: row.Source,
		SuggestedBy: row.SuggestedBy, SOPExcerpt: row.SopExcerpt,
		PublishedBy: row.PublishedBy, PublishedAt: row.PublishedAt,
	}
}

// CurrentProcedures is the newest version of each reason's procedure.
func CurrentProcedures(ctx context.Context, q *db.Queries, caseType string) (map[string]Procedure, error) {
	rows, err := q.CurrentProcedures(ctx, caseType)
	if err != nil {
		return nil, err
	}
	current := make(map[string]Procedure, len(rows))
	for _, row := range rows {
		current[row.ReasonCode] = procedureOf(row)
	}
	return current, nil
}

// CoverageRow is one reason code: its current procedure, or none, and how many open cases give it.
type CoverageRow struct {
	ReasonCode string     `json:"reason_code"`
	Title      string     `json:"title"`
	Procedure  *Procedure `json:"procedure"`
	OpenCases  int32      `json:"open_cases"`
}

type Coverage struct {
	CaseType string        `json:"case_type"`
	Written  int           `json:"written"`
	Missing  int           `json:"missing"`
	Reasons  []CoverageRow `json:"reasons"`
}

// ProcedureCoverage lists every reason code, missing procedures with open cases first.
func ProcedureCoverage(ctx context.Context, q *db.Queries, caseType string) (Coverage, error) {
	if err := checkProcedureCaseType(caseType); err != nil {
		return Coverage{}, err
	}
	current, err := CurrentProcedures(ctx, q, caseType)
	if err != nil {
		return Coverage{}, err
	}
	open := map[string]int32{}
	type reason struct{ code, title string }
	var reasons []reason
	if caseType == "alert" {
		// Alert kinds are data: the built-in ones, and any a policy publish added.
		counts, err := q.OpenAlertCasesByKind(ctx)
		if err != nil {
			return Coverage{}, err
		}
		for _, row := range counts {
			open[row.ReasonCode] = row.OpenCases
		}
		codes, err := q.ListReasonCodes(ctx, caseType)
		if err != nil {
			return Coverage{}, err
		}
		for _, code := range codes {
			reasons = append(reasons, reason{code, alerts.KindTitle(code)})
		}
	} else {
		counts, err := q.OpenCasesByReason(ctx)
		if err != nil {
			return Coverage{}, err
		}
		for _, row := range counts {
			open[row.ReasonCode] = row.OpenCases
		}
		for _, info := range investigation.Catalog {
			reasons = append(reasons, reason{string(info.Code), info.Title})
		}
	}
	coverage := Coverage{CaseType: caseType, Reasons: []CoverageRow{}}
	var missing, written []CoverageRow
	for _, info := range reasons {
		row := CoverageRow{ReasonCode: info.code, Title: info.title, OpenCases: open[info.code]}
		if procedure, ok := current[info.code]; ok {
			row.Procedure = &procedure
			written = append(written, row)
			continue
		}
		missing = append(missing, row)
	}
	// Missing first, the ones blocking the most open cases at the top; catalog order otherwise.
	slices.SortStableFunc(missing, func(a, b CoverageRow) int { return cmp.Compare(b.OpenCases, a.OpenCases) })
	coverage.Reasons = append(append(coverage.Reasons, missing...), written...)
	coverage.Written, coverage.Missing = len(written), len(missing)
	return coverage, nil
}

// ProcedureHistory is every version of one reason's procedure, newest first.
func ProcedureHistory(ctx context.Context, q *db.Queries, caseType, reasonCode string) ([]Procedure, error) {
	if err := checkProcedureCaseType(caseType); err != nil {
		return nil, err
	}
	if known, err := knownReason(ctx, q, caseType, reasonCode); err != nil || !known {
		return nil, cmp.Or(err, unknownReason(reasonCode))
	}
	rows, err := q.ProcedureHistory(ctx, db.ProcedureHistoryParams{CaseType: caseType, ReasonCode: reasonCode})
	if err != nil {
		return nil, err
	}
	history := make([]Procedure, 0, len(rows))
	for _, row := range rows {
		history = append(history, procedureOf(row))
	}
	return history, nil
}

// FromSuggestion records that a procedure started as an SOP suggestion, and which suggester made it.
type FromSuggestion struct {
	SuggestedBy string `json:"suggested_by"`
	SOPExcerpt  string `json:"sop_excerpt"`
}

type PublishProcedureRequest struct {
	CaseType       string          `json:"case_type"`
	ReasonCode     string          `json:"reason_code"`
	BasedOnVersion *int32          `json:"based_on_version"` // 0 when none is written yet.
	Verify         string          `json:"verify"`
	WhereToLook    string          `json:"where_to_look"`
	WhatToDo       string          `json:"what_to_do"`
	EscalateWhen   string          `json:"escalate_when"`
	Note           string          `json:"note"`
	FromSuggestion *FromSuggestion `json:"from_suggestion"`
}

// PublishProcedure makes a new version of one reason's procedure current.
func PublishProcedure(ctx context.Context, q *db.Queries, publisher string, now time.Time,
	request PublishProcedureRequest) (Procedure, error) {
	if err := checkProcedureCaseType(request.CaseType); err != nil {
		return Procedure{}, err
	}
	if known, err := knownReason(ctx, q, request.CaseType, request.ReasonCode); err != nil || !known {
		return Procedure{}, cmp.Or(err, unknownReason(request.ReasonCode))
	}
	var problems []domain.Problem
	fields := []struct {
		name  string
		value *string
		limit int
	}{
		{"verify", &request.Verify, MaxProcedureField},
		{"where_to_look", &request.WhereToLook, MaxProcedureField},
		{"what_to_do", &request.WhatToDo, MaxProcedureField},
		{"escalate_when", &request.EscalateWhen, MaxProcedureField},
		{"note", &request.Note, 2000},
	}
	for _, f := range fields {
		*f.value = strings.TrimSpace(*f.value)
		if *f.value == "" {
			problems = append(problems, domain.Problem{Field: f.name, Code: "required", Message: "Fill this in."})
		} else if utf8.RuneCountInString(*f.value) > f.limit {
			problems = append(problems, domain.Problem{
				Field: f.name, Code: "too_long", Message: fmt.Sprintf("Keep it to %d characters.", f.limit),
			})
		}
	}
	if request.BasedOnVersion == nil {
		problems = append(problems, domain.Problem{
			Field: "based_on_version", Code: "based_on_required",
			Message: "Give the version you started from (0 if none is written yet).",
		})
	}
	source := "manual"
	var suggestedBy, excerpt *string
	if s := request.FromSuggestion; s != nil {
		by, text := strings.TrimSpace(s.SuggestedBy), strings.TrimSpace(s.SOPExcerpt)
		if by == "" || text == "" {
			problems = append(problems, domain.Problem{
				Field: "from_suggestion", Code: "incomplete_suggestion",
				Message: "Give the suggester and the SOP excerpt it matched.",
			})
		}
		source, suggestedBy, excerpt = "sop_suggestion", &by, &text
	}
	if len(problems) > 0 {
		return Procedure{}, domain.Invalid(problems...)
	}

	history, err := q.ProcedureHistory(ctx, db.ProcedureHistoryParams{
		CaseType: request.CaseType, ReasonCode: request.ReasonCode,
	})
	if err != nil {
		return Procedure{}, err
	}
	var current int32
	if len(history) > 0 {
		current = history[0].Version
	}
	if *request.BasedOnVersion != current {
		return Procedure{}, staleProcedure(current)
	}
	row, err := q.InsertProcedureVersion(ctx, db.InsertProcedureVersionParams{
		CaseType: request.CaseType, ReasonCode: request.ReasonCode, Version: current + 1,
		Verify: request.Verify, WhereToLook: request.WhereToLook, WhatToDo: request.WhatToDo,
		EscalateWhen: request.EscalateWhen, Note: request.Note, Source: source,
		SuggestedBy: suggestedBy, SopExcerpt: excerpt, PublishedBy: publisher, PublishedAt: now,
	})
	if isUniqueViolation(err) {
		return Procedure{}, staleProcedure(current + 1)
	}
	if err != nil {
		return Procedure{}, fmt.Errorf("publish procedure: %w", err)
	}
	return procedureOf(row), nil
}

// ProcedureCaseTypes are the case types procedures are written for: a withdrawal's failing
// reasons, and an alert's kind.
var ProcedureCaseTypes = []string{"withdrawal", "alert"}

func checkProcedureCaseType(caseType string) error {
	if slices.Contains(ProcedureCaseTypes, caseType) {
		return nil
	}
	return domain.Invalid(domain.Problem{
		Field: "case_type", Code: "no_procedures_for_case_type",
		Message: "Procedures are written for withdrawal and alert cases so far.",
	})
}

// knownReason: a withdrawal reason is one a check gives; an alert reason is a kind on file.
func knownReason(ctx context.Context, q *db.Queries, caseType, code string) (bool, error) {
	if caseType == "withdrawal" {
		return investigation.KnownReason(investigation.ReasonCode(code)), nil
	}
	codes, err := q.ListReasonCodes(ctx, caseType)
	return slices.Contains(codes, code), err
}

func staleProcedure(current int32) error {
	return domain.Conflict(domain.Problem{
		Field: "based_on_version", Code: "stale_procedure",
		Message: fmt.Sprintf("Version %d is now current. Reload it and make your change again.", current),
	})
}

func unknownReason(code string) error {
	return domain.Invalid(domain.Problem{
		Field: "reason_code", Code: "unknown_reason_code",
		Message: fmt.Sprintf("%q is not a reason any check gives.", code),
	})
}
