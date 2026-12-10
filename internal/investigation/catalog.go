package investigation

// ReasonInfo describes a reason code for people: a plain title, and the words an SOP section
// about it is likely to use (the keyword suggester matches on them).
type ReasonInfo struct {
	Code     ReasonCode `json:"reason_code"`
	Title    string     `json:"title"`
	Keywords []string   `json:"-"`
}

// Catalog is every reason a withdrawal check can give, in the order ops reads them. A test keeps
// it equal to the reason_codes table, so a procedure can be written for exactly these.
var Catalog = []ReasonInfo{
	{ReasonUnrecognizedState, "A status the service doesn't recognize", []string{"unknown status", "unrecognized", "unrecognised", "new status"}},
	{ReasonCheckFailedToRun, "A check could not run", []string{"check failed", "system error", "could not run"}},
	{ReasonKycNotVerified, "Identity not verified", []string{"kyc", "identity", "verification", "verify id"}},
	{ReasonAccountOnHold, "Account on hold", []string{"account hold", "on hold", "account standing"}},
	{ReasonAccountSuspended, "Account suspended", []string{"suspended", "suspension"}},
	{ReasonAccountClosedForFraud, "Account closed for fraud", []string{"closed for fraud", "fraud closure", "closed account"}},
	{ReasonDepositPending, "A funding deposit is still pending", []string{"pending deposit", "deposit pending", "unsettled deposit"}},
	{ReasonDepositReversed, "A funding deposit was reversed", []string{"reversed", "reversal", "returned deposit", "ach return"}},
	{ReasonDepositChargedBack, "A funding deposit was charged back", []string{"chargeback", "charged back", "dispute"}},
	{ReasonWinningsFromUnsettledBet, "Winnings from a bet that hasn't settled", []string{"unsettled bet", "open bet", "not settled", "winnings"}},
	{ReasonWinningsWithoutBet, "Winnings with no matching bet", []string{"no bet", "missing bet", "winnings without"}},
	{ReasonBalanceLedgerMismatch, "Balance doesn't match the ledger", []string{"ledger", "balance mismatch", "reconcile balance"}},
	{ReasonFundsNotReserved, "Funds not reserved by the wallet", []string{"reserve", "reservation", "not reserved"}},
	{ReasonReservationAmountMismatch, "Reserved amount differs from the request", []string{"reservation amount", "reserved amount"}},
	{ReasonReservationReleased, "The wallet released the reservation", []string{"reservation released", "released funds"}},
	{ReasonInsufficientFunds, "Not enough funds", []string{"insufficient", "not enough funds", "negative balance"}},
	{ReasonPayoutMethodNotOwned, "Payout method belongs to someone else", []string{"not owned", "third party", "someone else's"}},
	{ReasonPayoutMethodNeverDeposited, "Payout method never used to deposit", []string{"never deposited", "closed loop", "same method"}},
	{ReasonPayoutMethodNew, "Payout method added recently", []string{"new method", "new payout method", "recently added", "new bank"}},
	{ReasonPayoutNameMismatch, "Name on the payout method doesn't match", []string{"name mismatch", "name match", "account holder name"}},
	{ReasonBusinessAccountUnverified, "Business account not verified", []string{"business account", "company account", "kyb"}},
	{ReasonDepositThenWithdraw, "Deposited and withdrew with little play", []string{"deposit then withdraw", "little play", "turnover", "laundering", "pass-through"}},
	{ReasonLinkedAccounts, "Linked to other accounts", []string{"linked account", "multiple accounts", "shared device", "multi-accounting"}},
	{ReasonWithdrawalAboveLimit, "Above the large-withdrawal limit", []string{"large withdrawal", "above limit", "limit", "high value"}},
	{ReasonRapidWithdrawals, "Several withdrawals in a short time", []string{"velocity", "rapid", "many withdrawals", "frequency"}},
	{ReasonUnusualAmount, "Much larger than this customer's usual", []string{"unusual amount", "typical amount", "out of pattern"}},
	{ReasonPossibleStructuring, "Possible structuring under the limit", []string{"structuring", "just under", "split withdrawals", "sar"}},
	{ReasonBonusWageringIncomplete, "Bonus wagering not complete", []string{"bonus", "wagering", "promo", "playthrough"}},
	{ReasonOpenRiskAlert, "An open risk alert on the account", []string{"risk alert", "open alert", "alert"}},
	{ReasonProcessorCaseOpen, "An open chargeback or declined payment", []string{"chargeback case", "dispute", "declined payment", "ach return", "processor"}},
	{ReasonProcessorStatusUnknown, "A processor status nobody has mapped", []string{"processor status", "unknown status", "status map", "unmapped"}},
	{ReasonTradeReviewOpen, "An open trade review on the account", []string{"trade review", "promo abuse", "trading", "turnover"}},
}

// KnownReason reports whether code is a reason a withdrawal check can give.
func KnownReason(code ReasonCode) bool {
	for _, info := range Catalog {
		if info.Code == code {
			return true
		}
	}
	return false
}
