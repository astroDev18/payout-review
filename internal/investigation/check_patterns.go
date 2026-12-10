package investigation

import (
	"fmt"
	"slices"
	"time"
)

// depositThenWithdraw is check 7: money deposited and withdrawn with little staked in between
// is a laundering signal.
func depositThenWithdraw(c CustomerContext, w Candidate, p Policy) CheckResult {
	windowStart := w.RequestedAt.Add(-p.QuickTurnaround)
	var deposited int64
	var firstDeposit time.Time
	recent := 0
	for _, deposit := range c.Deposits {
		if deposit.CreatedAt.Before(windowStart) || deposit.CreatedAt.After(w.RequestedAt) {
			continue
		}
		recent++
		deposited += deposit.AmountCents
		if firstDeposit.IsZero() || deposit.CreatedAt.Before(firstDeposit) {
			firstDeposit = deposit.CreatedAt
		}
	}
	if recent == 0 {
		return newResult(CheckDepositThenWithdraw, nil, Evidence{"recent_deposits": 0})
	}

	var staked int64
	for _, bet := range c.Bets {
		if !bet.PlacedAt.Before(firstDeposit) && !bet.PlacedAt.After(w.RequestedAt) {
			staked += bet.StakeCents
		}
	}
	var reasons []Reason
	// Cross-multiplied so the ratio staked/deposited < percent/100 needs no division or floats.
	if staked*100 < deposited*p.MinTurnoverPercent {
		reasons = append(reasons, hold(ReasonDepositThenWithdraw, fmt.Sprintf(
			"%s deposited in the %s before this request, but only %s staked since.",
			usd(deposited), inHours(p.QuickTurnaround), usd(staked))))
	}
	return newResult(CheckDepositThenWithdraw, reasons, Evidence{
		"recent_deposits":    recent,
		"deposited_cents":    deposited,
		"staked_since_cents": staked,
	})
}

// linkedAccounts is check 8: the same card, bank account or device used by another customer.
func linkedAccounts(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	var reasons []Reason
	var linked []string
	for _, link := range c.Links {
		reasons = append(reasons, hold(ReasonLinkedAccounts,
			fmt.Sprintf("Shares a %s (%s) with customer %s.", link.Via, link.Value, link.CustomerID)))
		linked = append(linked, link.CustomerID)
	}
	slices.Sort(linked)
	return newResult(CheckLinkedAccounts, reasons, Evidence{"linked_customers": slices.Compact(linked)})
}

// velocity is check 9: unusually large or rapid withdrawals, relative to the limit and to the
// customer's own history, including several just under the limit (structuring).
func velocity(c CustomerContext, w Candidate, p Policy) CheckResult {
	amount := w.AmountCents
	var earlier []PastRequest
	for _, request := range c.PastRequests {
		if !request.RequestedAt.After(w.RequestedAt) {
			earlier = append(earlier, request)
		}
	}
	var reasons []Reason

	if amount >= p.LargeWithdrawalCents {
		reasons = append(reasons, hold(ReasonWithdrawalAboveLimit, fmt.Sprintf(
			"%s is at or above the %s review limit.", usd(amount), usd(p.LargeWithdrawalCents))))
	}

	rapidStart := w.RequestedAt.Add(-p.RapidWindow)
	recent := 0
	for _, request := range earlier {
		if request.RequestedAt.After(rapidStart) {
			recent++
		}
	}
	if recent+1 > p.MaxWithdrawalsPerWindow {
		reasons = append(reasons, hold(ReasonRapidWithdrawals, fmt.Sprintf(
			"This is withdrawal %d within %s; the limit is %d.",
			recent+1, inHours(p.RapidWindow), p.MaxWithdrawalsPerWindow)))
	}

	var paid []int64
	for _, request := range earlier {
		if request.PaidAt != nil {
			paid = append(paid, request.AmountCents)
		}
	}
	typical, hasTypical := lowMedian(paid)
	if hasTypical && len(paid) >= p.MinHistoryForTypicalAmount && amount > typical*p.UnusualAmountMultiple {
		reasons = append(reasons, hold(ReasonUnusualAmount, fmt.Sprintf(
			"%s is more than %dx this customer's typical payout of %s.",
			usd(amount), p.UnusualAmountMultiple, usd(typical))))
	}

	floor := p.LargeWithdrawalCents * p.StructuringFloorPercent / 100
	justUnder := func(cents int64) bool { return cents >= floor && cents < p.LargeWithdrawalCents }
	structuringStart := w.RequestedAt.Add(-p.StructuringWindow)
	nearLimit := 0
	for _, request := range earlier {
		if request.RequestedAt.After(structuringStart) && justUnder(request.AmountCents) {
			nearLimit++
		}
	}
	if justUnder(amount) {
		nearLimit++
	}
	if nearLimit >= p.StructuringCount {
		reasons = append(reasons, hold(ReasonPossibleStructuring, fmt.Sprintf(
			"%d withdrawals in %d days just under the %s limit.",
			nearLimit, int(p.StructuringWindow.Hours()/24), usd(p.LargeWithdrawalCents))))
	}

	var typicalEvidence any
	if hasTypical {
		typicalEvidence = typical
	}
	return newResult(CheckVelocity, reasons, Evidence{
		"requests_in_rapid_window": recent,
		"typical_payout_cents":     typicalEvidence,
		"paid_history_count":       len(paid),
		"near_limit_count":         nearLimit,
	})
}

// lowMedian is the lower middle value, so the "typical" amount is always a real past payout
// and never needs a float average.
func lowMedian(values []int64) (int64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)-1)/2], true
}
