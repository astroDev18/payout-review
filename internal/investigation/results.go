package investigation

import (
	"fmt"
	"time"
)

type CheckName string

const (
	CheckAccountStanding     CheckName = "account_standing"
	CheckSourceOfFunds       CheckName = "source_of_funds"
	CheckWinningsSettled     CheckName = "winnings_settled"
	CheckBalanceIntegrity    CheckName = "balance_integrity"
	CheckFundsReserved       CheckName = "funds_reserved"
	CheckPayoutDestination   CheckName = "payout_destination"
	CheckNameMatch           CheckName = "name_match"
	CheckDepositThenWithdraw CheckName = "deposit_then_withdraw"
	CheckLinkedAccounts      CheckName = "linked_accounts"
	CheckVelocity            CheckName = "velocity"
	CheckBonusWagering       CheckName = "bonus_wagering"
	CheckRiskAlerts          CheckName = "risk_alerts"
	CheckProcessorReports    CheckName = "processor_reports"
	CheckTradeReviews        CheckName = "trade_reviews"
)

type CheckOutcome string

const (
	OutcomePass   CheckOutcome = "pass"
	OutcomeHold   CheckOutcome = "hold"
	OutcomeReject CheckOutcome = "reject"
)

type Severity string

const (
	SeverityHold   Severity = "hold"
	SeverityReject Severity = "reject"
)

// ReasonCode is stable: partners and reviewers can match on it across releases.
type ReasonCode string

const (
	ReasonUnrecognizedState          ReasonCode = "unrecognized_state"
	ReasonCheckFailedToRun           ReasonCode = "check_failed_to_run"
	ReasonKycNotVerified             ReasonCode = "kyc_not_verified"
	ReasonAccountOnHold              ReasonCode = "account_on_hold"
	ReasonAccountSuspended           ReasonCode = "account_suspended"
	ReasonAccountClosedForFraud      ReasonCode = "account_closed_for_fraud"
	ReasonDepositPending             ReasonCode = "deposit_pending"
	ReasonDepositReversed            ReasonCode = "deposit_reversed"
	ReasonDepositChargedBack         ReasonCode = "deposit_charged_back"
	ReasonWinningsFromUnsettledBet   ReasonCode = "winnings_from_unsettled_bet"
	ReasonWinningsWithoutBet         ReasonCode = "winnings_without_bet"
	ReasonBalanceLedgerMismatch      ReasonCode = "balance_ledger_mismatch"
	ReasonFundsNotReserved           ReasonCode = "funds_not_reserved"
	ReasonReservationAmountMismatch  ReasonCode = "reservation_amount_mismatch"
	ReasonReservationReleased        ReasonCode = "reservation_released"
	ReasonInsufficientFunds          ReasonCode = "insufficient_funds"
	ReasonPayoutMethodNotOwned       ReasonCode = "payout_method_not_owned"
	ReasonPayoutMethodNeverDeposited ReasonCode = "payout_method_never_deposited"
	ReasonPayoutMethodNew            ReasonCode = "payout_method_new"
	ReasonPayoutNameMismatch         ReasonCode = "payout_name_mismatch"
	ReasonBusinessAccountUnverified  ReasonCode = "business_account_unverified"
	ReasonDepositThenWithdraw        ReasonCode = "deposit_then_withdraw"
	ReasonLinkedAccounts             ReasonCode = "linked_accounts"
	ReasonWithdrawalAboveLimit       ReasonCode = "withdrawal_above_limit"
	ReasonRapidWithdrawals           ReasonCode = "rapid_withdrawals"
	ReasonUnusualAmount              ReasonCode = "unusual_amount"
	ReasonPossibleStructuring        ReasonCode = "possible_structuring"
	ReasonBonusWageringIncomplete    ReasonCode = "bonus_wagering_incomplete"
	ReasonOpenRiskAlert              ReasonCode = "open_risk_alert"
	ReasonProcessorCaseOpen          ReasonCode = "processor_case_open"
	ReasonProcessorStatusUnknown     ReasonCode = "processor_status_unknown"
	ReasonTradeReviewOpen            ReasonCode = "trade_review_open"
)

// SARTriggers are patterns Compliance reviews for a Suspicious Activity Report. We flag them;
// we never file.
var SARTriggers = map[ReasonCode]bool{
	ReasonDepositThenWithdraw: true,
	ReasonLinkedAccounts:      true,
	ReasonDepositChargedBack:  true,
	ReasonDepositReversed:     true,
	ReasonPossibleStructuring: true,
}

type Reason struct {
	Code     ReasonCode `json:"code"`
	Message  string     `json:"message"`
	Severity Severity   `json:"severity"`
	// False for hard stops: a reviewer may reject or hold, but never approve past one.
	Overridable bool `json:"overridable"`
	// For an unrecognised value: which field ("bet status"), the word sent ("graded"), and the
	// record it's on ("bet:b-1"). Cases are grouped by field and word, so a cause is looked at once.
	Field  string `json:"field,omitempty"`
	Value  string `json:"value,omitempty"`
	Record string `json:"record,omitempty"`
}

type Evidence map[string]any

// CheckResult is both what a check returns and what is stored on the recommendation.
type CheckResult struct {
	Check    CheckName    `json:"check"`
	Outcome  CheckOutcome `json:"outcome"`
	Reasons  []Reason     `json:"reasons"`
	Evidence Evidence     `json:"evidence"`
}

func newResult(check CheckName, reasons []Reason, evidence Evidence) CheckResult {
	outcome := OutcomePass
	for _, reason := range reasons {
		if reason.Severity == SeverityReject {
			outcome = OutcomeReject
			break
		}
		outcome = OutcomeHold
	}
	if reasons == nil {
		reasons = []Reason{} // Stored as [] rather than null, so readers never special-case it.
	}
	return CheckResult{Check: check, Outcome: outcome, Reasons: reasons, Evidence: evidence}
}

func hold(code ReasonCode, message string) Reason {
	return Reason{Code: code, Message: message, Severity: SeverityHold, Overridable: true}
}

func hardHold(code ReasonCode, message string) Reason {
	return Reason{Code: code, Message: message, Severity: SeverityHold, Overridable: false}
}

func reject(code ReasonCode, message string) Reason {
	return Reason{Code: code, Message: message, Severity: SeverityReject, Overridable: false}
}

// unrecognized is a value the service doesn't know: never guessed at, held for a person. what
// names it in the sentence; field, record and value let cases with the same cause be grouped.
func unrecognized(what, field, record, value string) Reason {
	r := hardHold(ReasonUnrecognizedState,
		fmt.Sprintf("%s is %q, a value this service doesn't recognize, so approval is blocked until someone checks it.", what, value))
	r.Field, r.Value, r.Record = field, value, record
	return r
}

// usd formats cents with integer math only, so no float ever touches money: 12345 -> "$123.45".
func usd(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s$%s.%02d", sign, thousands(cents/100), cents%100)
}

func thousands(n int64) string {
	digits := fmt.Sprintf("%d", n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func inHours(span time.Duration) string {
	return fmt.Sprintf("%d hours", int64(span.Hours()))
}

func dateOf(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}
