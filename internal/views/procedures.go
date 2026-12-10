package views

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
)

// ReasonProcedure is one reason on a recommendation and the procedure written for it, if any.
// A nil Procedure is shown as "No written procedure".
type ReasonProcedure struct {
	ReasonCode string           `json:"reason_code"`
	Title      string           `json:"title"`
	Procedure  *rules.Procedure `json:"procedure"`
}

// ShownProcedures is what the desk shows for these checks: each distinct reason, in check order,
// with its current procedure. Decide uses the same function, so what is recorded is what was shown.
func ShownProcedures(ctx context.Context, q *db.Queries, checks []investigation.CheckResult) ([]ReasonProcedure, error) {
	current, err := rules.CurrentProcedures(ctx, q, "withdrawal")
	if err != nil {
		return nil, fmt.Errorf("load procedures: %w", err)
	}
	shown := []ReasonProcedure{}
	for _, check := range checks {
		for _, reason := range check.Reasons {
			code := string(reason.Code)
			if slices.ContainsFunc(shown, func(p ReasonProcedure) bool { return p.ReasonCode == code }) {
				continue
			}
			entry := ReasonProcedure{ReasonCode: code, Title: titleOf(reason.Code)}
			if procedure, ok := current[code]; ok {
				entry.Procedure = &procedure
			}
			shown = append(shown, entry)
		}
	}
	return shown, nil
}

// ProcedureIDs is the sorted IDs of the procedures in a shown list.
func ProcedureIDs(shown []ReasonProcedure) []int64 {
	ids := []int64{}
	for _, entry := range shown {
		if entry.Procedure != nil {
			ids = append(ids, entry.Procedure.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func titleOf(code investigation.ReasonCode) string {
	for _, info := range investigation.Catalog {
		if info.Code == code {
			return info.Title
		}
	}
	return string(code) // A code missing from the catalog still shows, never disappears.
}

// SimilarCase is a decided case that gave some of the same reasons: how a colleague called it.
type SimilarCase struct {
	CaseID            uuid.UUID              `json:"case_id"`
	ExternalReference string                 `json:"external_reference"`
	Outcome           domain.DecisionOutcome `json:"outcome"`
	Note              *string                `json:"note"`
	DecidedBy         *string                `json:"decided_by"`
	DecidedAt         time.Time              `json:"decided_at"`
	ReasonCodes       []string               `json:"reason_codes"`
	SharedReasons     int32                  `json:"shared_reasons"`
}

func similarCases(ctx context.Context, q *db.Queries, caseID uuid.UUID, shown []ReasonProcedure) ([]SimilarCase, error) {
	codes := make([]string, 0, len(shown))
	for _, entry := range shown {
		codes = append(codes, entry.ReasonCode)
	}
	similar := []SimilarCase{}
	if len(codes) == 0 {
		return similar, nil // A clean case has no reasons to compare on.
	}
	rows, err := q.SimilarDecidedCases(ctx, db.SimilarDecidedCasesParams{CaseID: caseID, Codes: codes})
	if err != nil {
		return nil, fmt.Errorf("load similar cases: %w", err)
	}
	for _, row := range rows {
		similar = append(similar, SimilarCase{
			CaseID: row.CaseID, ExternalReference: row.ExternalReference, Outcome: row.Outcome,
			Note: row.Note, DecidedBy: row.DecidedBy, DecidedAt: row.DecidedAt,
			ReasonCodes: row.ReasonCodes, SharedReasons: row.Shared,
		})
	}
	return similar, nil
}
