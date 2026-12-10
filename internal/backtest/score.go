package backtest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
)

// ListLimit caps each list in the JSON report; the CSV download carries every row.
const ListLimit = 1000

type Reason struct {
	Check    investigation.CheckName  `json:"check"`
	Code     investigation.ReasonCode `json:"code"`
	Message  string                   `json:"message"`
	HardStop bool                     `json:"hard_stop"`
}

// Disagreement is a row where the product and the reviewer differ, with the checks behind it.
type Disagreement struct {
	Row              int                   `json:"row"`
	WithdrawalID     string                `json:"withdrawal_id"`
	CustomerID       string                `json:"customer_id"`
	AmountCents      int64                 `json:"amount_cents"`
	RequestedAt      time.Time             `json:"requested_at"`
	ReviewerDecision domain.Recommendation `json:"reviewer_decision"`
	ReviewerWord     string                `json:"reviewer_word"` // As written in the file.
	Reviewer         *string               `json:"reviewer"`
	Recommendation   domain.Recommendation `json:"recommendation"`
	Reasons          []Reason              `json:"reasons"`
}

// Workload is what auto-clear would have taken off the reviewers' plate.
type Workload struct {
	Cases          int     `json:"cases"`       // Rows scored.
	WouldClear     int     `json:"would_clear"` // Passed every check, within the caps.
	ClearedAgreed  int     `json:"cleared_agreed"`
	ClearedLooser  int     `json:"cleared_looser"` // Would clear, but a reviewer held or rejected.
	OverCap        int     `json:"over_cap"`       // Passed every check, but over a dollar cap.
	NeedsPerson    int     `json:"needs_person"`   // Cases − cases cleared.
	MinutesPerCase float64 `json:"minutes_per_case"`
	HoursSaved     string  `json:"hours_saved"` // One decimal place.
	Formula        string  `json:"formula"`
}

type Report struct {
	PolicyVersion    string `json:"policy_version"`
	RowsInFile       int    `json:"rows_in_file"`
	Scored           int    `json:"scored"`
	Agreed           int    `json:"agreed"`
	AgreementPercent string `json:"agreement_percent"`
	Stricter         int    `json:"stricter"`
	Looser           int    `json:"looser"`
	// The callout: the product would have approved what a person rejected.
	ApprovedRejected int                                                     `json:"approved_what_a_person_rejected"`
	Matrix           map[domain.Recommendation]map[domain.Recommendation]int `json:"matrix"` // [reviewer][product].
	LooserCases      []Disagreement                                          `json:"looser_cases"`
	StricterCases    []Disagreement                                          `json:"stricter_cases"`
	NotScored        []NotScored                                             `json:"not_scored"`
	NotScoredCount   int                                                     `json:"not_scored_count"`
	RowProblems      []RowProblem                                            `json:"row_problems"`
	BadRowCount      int                                                     `json:"bad_row_count"`
	Duplicates       []Duplicate                                             `json:"duplicates"`
	Truncated        bool                                                    `json:"truncated"` // A list hit ListLimit.
	Workload         Workload                                                `json:"workload"`
	Assumptions      []string                                                `json:"assumptions"`
}

// Outcome is one row's result, for the CSV download.
type Outcome struct {
	Row            Row
	Comparison     string // agree, stricter, looser, not_scored.
	Recommendation domain.Recommendation
	Reasons        []Reason
	WouldClear     bool
	Message        string
}

// Result is the report plus every row's outcome, which only the CSV download needs.
type Result struct {
	Report   Report
	Outcomes []Outcome
	Problems []RowProblem
}

var severity = map[domain.Recommendation]int{
	domain.RecommendApprove: 0, domain.RecommendHold: 1, domain.RecommendReject: 2,
}

// Run scores a file. Call it inside a read-only transaction: it reads and never writes.
func Run(ctx context.Context, q *db.Queries, data []byte, o Options, policy rules.Active, now time.Time) (Result, error) {
	t, err := readTable(data)
	if err != nil {
		return Result{}, err
	}
	location, decisions, problems := parseOptions(o)
	index, columnProblems := t.columnIndex(o.Columns, requiredFields, optionalFields)
	if problems = append(problems, columnProblems...); len(problems) > 0 {
		return Result{}, domain.Invalid(problems...)
	}
	rows, rowProblems, duplicates := parseRows(t, index, o, location, decisions, now)

	customerIDs, methodIDs := []string{}, []string{}
	for _, r := range rows {
		customerIDs = append(customerIDs, r.CustomerID)
		methodIDs = append(methodIDs, r.PayoutMethodID)
	}
	slices.Sort(customerIDs)
	slices.Sort(methodIDs)
	customers, err := loadCustomers(ctx, q, slices.Compact(customerIDs))
	if err != nil {
		return Result{}, err
	}
	methods := map[string]db.PaymentMethod{}
	ids := slices.Compact(methodIDs)
	for start := 0; start < len(ids); start += batchSize {
		found, err := q.PaymentMethodsByID(ctx, ids[start:min(start+batchSize, len(ids))])
		if err != nil {
			return Result{}, fmt.Errorf("load payout methods: %w", err)
		}
		for _, m := range found {
			methods[m.ID] = m
		}
	}

	result := Result{Problems: rowProblems}
	report := Report{
		PolicyVersion: policy.Version.Label, RowsInFile: len(t.records), Matrix: emptyMatrix(),
		LooserCases: []Disagreement{}, StricterCases: []Disagreement{}, NotScored: []NotScored{},
		RowProblems: limited(rowProblems), BadRowCount: len(rowProblems), Duplicates: duplicates,
	}
	report.Truncated = len(rowProblems) > ListLimit
	var looser, stricter []Disagreement
	for _, row := range rows {
		c, skipped := asOf(customers[row.CustomerID], methods, row)
		if skipped != nil {
			report.NotScoredCount++
			report.NotScored = append(report.NotScored, *skipped)
			result.Outcomes = append(result.Outcomes, Outcome{Row: row, Comparison: "not_scored", Message: skipped.Message})
			continue
		}
		candidate := investigation.Candidate{
			CustomerID: row.CustomerID, PayoutMethodID: row.PayoutMethodID, AmountCents: row.AmountCents,
			ExternalReference: row.WithdrawalID, RequestedAt: row.RequestedAt,
		}
		judged := investigation.Investigate(c, candidate, policy.Checks)
		recommendation := judged.Recommendation
		reasons := reasonsOf(judged)
		report.Scored++
		report.Matrix[row.Decision][recommendation]++
		outcome := Outcome{Row: row, Recommendation: recommendation, Reasons: reasons}
		switch {
		case recommendation == row.Decision:
			report.Agreed++
			outcome.Comparison = "agree"
		case severity[recommendation] > severity[row.Decision]:
			report.Stricter++
			outcome.Comparison = "stricter"
			stricter = append(stricter, disagreement(row, recommendation, reasons))
		default:
			report.Looser++
			outcome.Comparison = "looser"
			if recommendation == domain.RecommendApprove && row.Decision == domain.RecommendReject {
				report.ApprovedRejected++
			}
			looser = append(looser, disagreement(row, recommendation, reasons))
		}
		result.Outcomes = append(result.Outcomes, outcome)
	}
	report.AgreementPercent = percent(report.Agreed, report.Scored)

	// Looser first, worst first: approving what a person rejected, then what they held.
	slices.SortStableFunc(looser, func(a, b Disagreement) int {
		gapA := severity[a.ReviewerDecision] - severity[a.Recommendation]
		gapB := severity[b.ReviewerDecision] - severity[b.Recommendation]
		return cmp.Or(cmp.Compare(gapB, gapA), cmp.Compare(severity[a.Recommendation], severity[b.Recommendation]))
	})
	report.LooserCases, report.StricterCases = limited(looser), limited(stricter)
	report.Truncated = report.Truncated || len(looser) > ListLimit || len(stricter) > ListLimit
	if len(report.NotScored) > ListLimit {
		report.NotScored, report.Truncated = report.NotScored[:ListLimit], true
	}

	report.Workload = workload(result.Outcomes, report.Scored, o.MinutesPerCase, policy.Version.Autonomy)
	report.Assumptions = assumptions(report.Workload, policy.Version)
	result.Report = report
	return result, nil
}

func limited[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	if len(list) > ListLimit {
		return list[:ListLimit]
	}
	return list
}

func reasonsOf(judged investigation.Investigation) []Reason {
	reasons := []Reason{}
	for _, result := range judged.Results {
		for _, r := range result.Reasons {
			reasons = append(reasons, Reason{Check: result.Check, Code: r.Code, Message: r.Message, HardStop: !r.Overridable})
		}
	}
	return reasons
}

func disagreement(row Row, recommendation domain.Recommendation, reasons []Reason) Disagreement {
	d := Disagreement{
		Row: row.Line, WithdrawalID: row.WithdrawalID, CustomerID: row.CustomerID, AmountCents: row.AmountCents,
		RequestedAt: row.RequestedAt, ReviewerDecision: row.Decision, ReviewerWord: row.RawDecision,
		Recommendation: recommendation, Reasons: reasons,
	}
	if row.Reviewer != "" {
		reviewer := row.Reviewer
		d.Reviewer = &reviewer
	}
	return d
}

// workload simulates auto-clear under the current policy's caps, in request order, so the
// daily cap runs out the way it would have. Only clears a reviewer also approved count as
// hours saved: a clear a person refused is a risk, not a saving.
func workload(outcomes []Outcome, scored int, minutes float64, autonomy rules.Autonomy) Workload {
	w := Workload{Cases: scored, MinutesPerCase: minutes}
	order := make([]int, 0, len(outcomes))
	for i, o := range outcomes {
		if o.Comparison != "not_scored" && o.Recommendation == domain.RecommendApprove {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return outcomes[a].Row.RequestedAt.Compare(outcomes[b].Row.RequestedAt)
	})
	dayTotals := map[string]int64{}
	for _, i := range order {
		o := &outcomes[i]
		day := o.Row.RequestedAt.UTC().Format(time.DateOnly)
		if (autonomy.AutoClearMaxCents > 0 && o.Row.AmountCents > autonomy.AutoClearMaxCents) ||
			(autonomy.AutoClearDailyCents > 0 && dayTotals[day]+o.Row.AmountCents > autonomy.AutoClearDailyCents) {
			w.OverCap++
			continue
		}
		dayTotals[day] += o.Row.AmountCents
		o.WouldClear = true
		w.WouldClear++
		if o.Row.Decision == domain.RecommendApprove {
			w.ClearedAgreed++
		} else {
			w.ClearedLooser++
		}
	}
	w.NeedsPerson = scored - w.WouldClear
	tenths := int64(float64(w.ClearedAgreed)*minutes/6 + 0.5) // Hours × 10, rounded half up.
	w.HoursSaved = fmt.Sprintf("%d.%d", tenths/10, tenths%10)
	w.Formula = fmt.Sprintf("%d cases cleared that your reviewers also approved × %s minutes per case ÷ 60 = %s hours",
		w.ClearedAgreed, trimFloat(minutes), w.HoursSaved)
	return w
}

func trimFloat(f float64) string {
	return fmt.Sprintf("%g", f)
}

func assumptions(w Workload, version rules.PolicyVersion) []string {
	list := []string{
		"Hours saved: " + w.Formula + ". Minutes per case is your own figure.",
		"Only cases that pass every check can clear. Hard stops and rejections always go to a person.",
	}
	if w.ClearedLooser > 0 {
		list = append(list, fmt.Sprintf(
			"%d cases the product would have cleared were held or rejected by a reviewer. They aren't counted as savings; see Looser.",
			w.ClearedLooser))
	}
	a := version.Autonomy
	caps := "The current policy sets no auto-clear dollar caps, so none were applied."
	if a.AutoClearMaxCents > 0 || a.AutoClearDailyCents > 0 {
		caps = fmt.Sprintf("Auto-clear caps from %s: %s per case, %s per day (UTC days).",
			version.Label, capText(a.AutoClearMaxCents), capText(a.AutoClearDailyCents))
	}
	list = append(list, caps)
	if !a.AutoClear || a.Paused {
		list = append(list, "Auto-clear is off in the current policy, so this shows what it would save if it were switched on.")
	}
	list = append(list,
		"Each row is judged on data dated at or before its request time: later deposits, chargebacks, alerts and status changes are left out.",
		"Device links and payment-method verification are taken as they are today, because their history isn't kept.",
	)
	return list
}

func capText(cents int64) string {
	if cents == 0 {
		return "no cap"
	}
	return fmt.Sprintf("$%d", cents/100)
}

func emptyMatrix() map[domain.Recommendation]map[domain.Recommendation]int {
	matrix := map[domain.Recommendation]map[domain.Recommendation]int{}
	for decision := range severity {
		matrix[decision] = map[domain.Recommendation]int{}
		for product := range severity {
			matrix[decision][product] = 0
		}
	}
	return matrix
}

// percent is integer math to one decimal place: 7 of 8 -> "87.5%".
func percent(part, whole int) string {
	if whole == 0 {
		return "0.0%"
	}
	tenths := part * 1000 / whole
	return fmt.Sprintf("%d.%d%%", tenths/10, tenths%10)
}
