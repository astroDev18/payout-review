// Package shadow scores historical withdrawals with today's checks and reports how often the
// recommendation matched what a human actually decided. It runs read-only and stores nothing.
package shadow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
)

const MaxBatch = 1000

type Item struct {
	ExternalReference string                `json:"external_reference"`
	CustomerID        string                `json:"customer_id"`
	PayoutMethodID    string                `json:"payout_method_id"`
	AmountCents       int64                 `json:"amount_cents"`
	RequestedAt       time.Time             `json:"requested_at"`
	HumanDecision     domain.Recommendation `json:"human_decision"` // approve, hold or reject.
}

type Disagreement struct {
	ExternalReference string                     `json:"external_reference"`
	HumanDecision     domain.Recommendation      `json:"human_decision"`
	Recommendation    domain.Recommendation      `json:"recommendation"`
	Reasons           []investigation.ReasonCode `json:"reasons"`
}

type Report struct {
	PolicyVersion    string `json:"policy_version"`
	Scored           int    `json:"scored"`
	Agreed           int    `json:"agreed"`
	AgreementPercent string `json:"agreement_percent"`
	// Humans approved, the service would have held or rejected: the cases it would have caught.
	ServiceStricter int `json:"service_stricter"`
	// The service would have approved what a human held or rejected.
	ServiceLooser int `json:"service_looser"`
	// Matrix[human][service] counts every pairing.
	Matrix        map[domain.Recommendation]map[domain.Recommendation]int `json:"matrix"`
	Disagreements []Disagreement                                          `json:"disagreements"`
}

var decisions = []domain.Recommendation{domain.RecommendApprove, domain.RecommendHold, domain.RecommendReject}

// Score must run in a read-only transaction; the caller provides it.
func Score(ctx context.Context, q *db.Queries, items []Item, policy investigation.Policy) (Report, error) {
	if err := validate(items); err != nil {
		return Report{}, err
	}
	report := Report{PolicyVersion: policy.Version, Matrix: emptyMatrix(), Disagreements: []Disagreement{}}
	for i, item := range items {
		candidate := investigation.Candidate{
			CustomerID:        item.CustomerID,
			PayoutMethodID:    item.PayoutMethodID,
			AmountCents:       item.AmountCents,
			ExternalReference: item.ExternalReference,
			RequestedAt:       item.RequestedAt,
		}
		customerContext, err := investigation.LoadContext(ctx, q, candidate)
		if errors.Is(err, pgx.ErrNoRows) {
			return Report{}, domain.Invalid(domain.Problem{
				Field: fmt.Sprintf("items[%d]", i), Code: "unknown_reference",
				Message: "No such customer or payout method.",
			})
		}
		if err != nil {
			return Report{}, fmt.Errorf("score %s: %w", item.ExternalReference, err)
		}
		result := investigation.Investigate(customerContext, candidate, policy)
		recommendation := result.Recommendation

		report.Scored++
		report.Matrix[item.HumanDecision][recommendation]++
		if recommendation == item.HumanDecision {
			report.Agreed++
			continue
		}
		if item.HumanDecision == domain.RecommendApprove {
			report.ServiceStricter++
		}
		if recommendation == domain.RecommendApprove {
			report.ServiceLooser++
		}
		var codes []investigation.ReasonCode
		for _, reason := range result.Reasons() {
			codes = append(codes, reason.Code)
		}
		report.Disagreements = append(report.Disagreements, Disagreement{
			ExternalReference: item.ExternalReference,
			HumanDecision:     item.HumanDecision,
			Recommendation:    recommendation,
			Reasons:           codes,
		})
	}
	report.AgreementPercent = percent(report.Agreed, report.Scored)
	return report, nil
}

func validate(items []Item) error {
	if len(items) == 0 || len(items) > MaxBatch {
		return domain.Invalid(domain.Problem{
			Field: "items", Code: "invalid_batch_size", Message: fmt.Sprintf("Send 1 to %d items.", MaxBatch),
		})
	}
	var problems []domain.Problem
	for i, item := range items {
		field := fmt.Sprintf("items[%d]", i)
		if _, known := emptyMatrix()[item.HumanDecision]; !known {
			problems = append(
				problems,
				domain.Problem{
					Field:   field + ".human_decision",
					Code:    "invalid_decision",
					Message: "Use approve, hold or reject.",
				},
			)
		}
		if item.CustomerID == "" || item.PayoutMethodID == "" || item.ExternalReference == "" ||
			item.AmountCents <= 0 ||
			item.RequestedAt.IsZero() {
			problems = append(
				problems,
				domain.Problem{
					Field:   field,
					Code:    "incomplete_item",
					Message: "Every field is required; amount_cents must be positive.",
				},
			)
		}
	}
	if len(problems) > 0 {
		return domain.Invalid(problems...)
	}
	return nil
}

func emptyMatrix() map[domain.Recommendation]map[domain.Recommendation]int {
	matrix := map[domain.Recommendation]map[domain.Recommendation]int{}
	for _, human := range decisions {
		matrix[human] = map[domain.Recommendation]int{}
		for _, service := range decisions {
			matrix[human][service] = 0
		}
	}
	return matrix
}

// percent is formatted with integer math to one decimal place: 7 of 8 -> "87.5%".
func percent(part, whole int) string {
	if whole == 0 {
		return "0.0%"
	}
	tenths := part * 1000 / whole
	return fmt.Sprintf("%d.%d%%", tenths/10, tenths%10)
}

// Flip is one case whose recommendation a threshold change would alter.
type Flip struct {
	CaseID            uuid.UUID                  `json:"case_id"`
	ExternalReference string                     `json:"external_reference"`
	From              domain.Recommendation      `json:"from"`
	To                domain.Recommendation      `json:"to"`
	Reasons           []investigation.ReasonCode `json:"reasons"` // Under the proposed thresholds.
}

// Comparison is what a proposed threshold set would change on recent cases, before it's published.
type Comparison struct {
	CurrentVersion string `json:"current_version"`
	WindowDays     int    `json:"window_days"`
	Scored         int    `json:"scored"`
	Unchanged      int    `json:"unchanged"`
	Stricter       int    `json:"stricter"` // approve -> hold/reject, or hold -> reject.
	Looser         int    `json:"looser"`   // The other way: the change a risk lead most needs to see.
	Flips          []Flip `json:"flips"`    // Looser first, then stricter; at most MaxFlips.
	Truncated      bool   `json:"truncated"`
}

const MaxFlips = 25

var severity = map[domain.Recommendation]int{
	domain.RecommendApprove: 0, domain.RecommendHold: 1, domain.RecommendReject: 2,
}

// Compare runs each case under both threshold sets on today's data and counts the flips. Both
// sides are recomputed, so a flip is due to the thresholds alone, not to newer data.
func Compare(ctx context.Context, q *db.Queries, cases []db.WithdrawalCase,
	current, candidate investigation.Policy, windowDays int) (Comparison, error) {
	result := Comparison{CurrentVersion: current.Version, WindowDays: windowDays, Flips: []Flip{}}
	var looser, stricter []Flip
	for _, w := range cases {
		candidateCase := investigation.CandidateOf(w)
		customerContext, err := investigation.LoadContext(ctx, q, candidateCase)
		if err != nil {
			return Comparison{}, fmt.Errorf("compare %s: %w", w.ExternalReference, err)
		}
		before := investigation.Investigate(customerContext, candidateCase, current)
		after := investigation.Investigate(customerContext, candidateCase, candidate)
		result.Scored++
		if before.Recommendation == after.Recommendation {
			result.Unchanged++
			continue
		}
		var codes []investigation.ReasonCode
		for _, reason := range after.Reasons() {
			codes = append(codes, reason.Code)
		}
		flip := Flip{w.ID, w.ExternalReference, before.Recommendation, after.Recommendation, codes}
		if severity[after.Recommendation] > severity[before.Recommendation] {
			result.Stricter++
			stricter = append(stricter, flip)
		} else {
			result.Looser++
			looser = append(looser, flip)
		}
	}
	for _, flip := range append(looser, stricter...) {
		if len(result.Flips) == MaxFlips {
			result.Truncated = true
			break
		}
		result.Flips = append(result.Flips, flip)
	}
	return result, nil
}
