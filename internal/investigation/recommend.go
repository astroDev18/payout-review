package investigation

import (
	"fmt"
	"log/slog"
	"slices"

	"payoutreview/internal/domain"
)

type checkFunc func(CustomerContext, Candidate, Policy) CheckResult

type namedCheck struct {
	name CheckName
	run  checkFunc
}

// checks is every rule, in the order reviewers read them. Approval requires all of them.
var checks = []namedCheck{
	{CheckAccountStanding, accountStanding},
	{CheckSourceOfFunds, sourceOfFunds},
	{CheckWinningsSettled, winningsSettled},
	{CheckBalanceIntegrity, balanceIntegrity},
	{CheckFundsReserved, fundsReserved},
	{CheckPayoutDestination, payoutDestination},
	{CheckNameMatch, nameMatch},
	{CheckDepositThenWithdraw, depositThenWithdraw},
	{CheckLinkedAccounts, linkedAccounts},
	{CheckVelocity, velocity},
	{CheckBonusWagering, bonusWagering},
	{CheckRiskAlerts, riskAlerts},
	{CheckProcessorReports, processorReports},
	{CheckTradeReviews, tradeReviews},
}

type Investigation struct {
	Results        []CheckResult
	Recommendation domain.Recommendation
	PolicyVersion  string
}

func (i Investigation) Reasons() []Reason {
	var reasons []Reason
	for _, result := range i.Results {
		reasons = append(reasons, result.Reasons...)
	}
	return reasons
}

func (i Investigation) HardStops() []Reason {
	var stops []Reason
	for _, reason := range i.Reasons() {
		if !reason.Overridable {
			stops = append(stops, reason)
		}
	}
	return stops
}

func (i Investigation) SARReasons() []string {
	sar := []string{}
	for _, reason := range i.Reasons() {
		if SARTriggers[reason.Code] {
			sar = append(sar, string(reason.Code))
		}
	}
	slices.Sort(sar)
	return slices.Compact(sar)
}

// Investigate runs every check. No model is involved: this is the whole recommendation.
func Investigate(c CustomerContext, w Candidate, p Policy) Investigation {
	results := make([]CheckResult, 0, len(checks))
	for _, check := range checks {
		results = append(results, runSafely(check, c, w, p))
	}
	return Investigation{Results: results, Recommendation: Recommend(results), PolicyVersion: p.Version}
}

// Recommend approves only when every known check ran and passed; anything else is a stop.
func Recommend(results []CheckResult) domain.Recommendation {
	passed := map[CheckName]bool{}
	held := false
	for _, result := range results {
		switch result.Outcome {
		case OutcomeReject:
			return domain.RecommendReject
		case OutcomePass:
			passed[result.Check] = true
		default:
			held = true // A hold, or an outcome we don't recognize.
		}
	}
	if held {
		return domain.RecommendHold
	}
	for _, check := range checks {
		if !passed[check.name] {
			return domain.RecommendHold // A check that never reported.
		}
	}
	return domain.RecommendApprove
}

// runSafely turns a panicking check into a hard stop: a broken check must stop the payout,
// never wave it through.
func runSafely(check namedCheck, c CustomerContext, w Candidate, p Policy) (result CheckResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("check panicked", "check", check.name, "withdrawal", w.ExternalReference,
				"panic", fmt.Sprint(recovered))
			result = newResult(check.name, []Reason{hardHold(
				ReasonCheckFailedToRun,
				fmt.Sprintf(
					"The %s check could not run, so this withdrawal cannot be approved yet.",
					check.name,
				),
			)}, Evidence{})
		}
	}()
	return check.run(c, w, p)
}

// Finding is what a reviewer decided on: a check's outcome and reason codes, without the raw
// numbers, so a later deposit that changes nothing material doesn't force a re-review.
type Finding struct {
	Check   CheckName
	Outcome CheckOutcome
	Codes   []ReasonCode
}

func Findings(results []CheckResult) []Finding {
	findings := make([]Finding, 0, len(results))
	for _, result := range results {
		codes := make([]ReasonCode, 0, len(result.Reasons))
		for _, reason := range result.Reasons {
			codes = append(codes, reason.Code)
		}
		slices.Sort(codes)
		findings = append(findings, Finding{result.Check, result.Outcome, codes})
	}
	return findings
}

func SameFindings(a, b []CheckResult) bool {
	return slices.EqualFunc(Findings(a), Findings(b), func(x, y Finding) bool {
		return x.Check == y.Check && x.Outcome == y.Outcome && slices.Equal(x.Codes, y.Codes)
	})
}
