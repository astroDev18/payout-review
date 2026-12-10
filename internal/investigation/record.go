package investigation

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// Run loads the customer's context inside the caller's transaction and runs every check.
func Run(ctx context.Context, q *db.Queries, w db.WithdrawalCase, p Policy) (Investigation, error) {
	candidate := CandidateOf(w)
	customerContext, err := LoadContext(ctx, q, candidate)
	if err != nil {
		return Investigation{}, err
	}
	return Investigate(customerContext, candidate, p), nil
}

// Record runs every check as the automated reviewer and stores the result as a new row.
func Record(
	ctx context.Context,
	q *db.Queries,
	w db.WithdrawalCase,
	p Policy,
	narrator Narrator,
) (db.Recommendation, error) {
	investigation, err := Run(ctx, q, w, p)
	if err != nil {
		return db.Recommendation{}, err
	}
	checks, err := json.Marshal(investigation.Results)
	if err != nil {
		return db.Recommendation{}, fmt.Errorf("encode checks: %w", err)
	}
	// The model only sees ambiguous cases, and only after the outcome is fixed.
	var narrative *string
	if investigation.Recommendation == domain.RecommendHold {
		narrative = narrateSafely(ctx, narrator, investigation)
	}
	recommendation, err := q.InsertRecommendation(ctx, db.InsertRecommendationParams{
		CaseID:        w.ID,
		Outcome:       investigation.Recommendation,
		PolicyVersion: investigation.PolicyVersion,
		Checks:        checks,
		SarReasons:    investigation.SARReasons(),
		Narrative:     narrative,
		CreatedBy:     domain.ActorAutomatedReviewer,
	})
	if err != nil {
		return recommendation, err
	}
	// Every withdrawal an unmapped word blocks points at the one grouped case for that word, so
	// publishing a mapping can re-run exactly them.
	for _, result := range investigation.Results {
		ids, _ := result.Evidence["status_cases"].([]string)
		for _, id := range ids {
			caseID, err := uuid.Parse(id)
			if err != nil {
				return recommendation, fmt.Errorf("status case id %q: %w", id, err)
			}
			if err := q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: caseID, LinkedCaseID: w.ID, Reason: "blocked_by_status"}); err != nil {
				return recommendation, fmt.Errorf("link withdrawal to status case: %w", err)
			}
		}
	}
	return recommendation, nil
}

// StoredResults decodes the checks a recommendation was made from.
func StoredResults(recommendation db.Recommendation) ([]CheckResult, error) {
	var results []CheckResult
	if err := json.Unmarshal(recommendation.Checks, &results); err != nil {
		return nil, fmt.Errorf("decode recommendation %d checks: %w", recommendation.ID, err)
	}
	return results, nil
}
