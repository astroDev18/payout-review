package investigation

import (
	"fmt"
	"sort"
)

// processorReports is check 13: what the payment processors say about this customer's money. An
// open chargeback or decline is a hard stop until a person resolves it, including a partial one;
// so is a status word nobody has mapped, which is never guessed at.
func processorReports(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	var reasons []Reason
	for _, pc := range c.ProcessorCases {
		what := "A chargeback"
		if pc.Kind == "decline" {
			what = "A declined or returned payment"
		}
		amount := usd(pc.AmountCents)
		if pc.Partial {
			amount += " (partial)"
		}
		reasons = append(reasons, hardHold(ReasonProcessorCaseOpen, fmt.Sprintf(
			"%s of %s on deposit %s is open (case %s); it must be resolved first.", what, amount, pc.DepositID, pc.CaseID)))
	}
	// One reason per word, however many deposits carry it.
	words := map[string]UnknownStatus{}
	counts := map[string]int{}
	for _, u := range c.UnknownStatuses {
		key := u.Adapter + "|" + u.Word
		words[key] = u
		counts[key]++
	}
	keys := make([]string, 0, len(words))
	for key := range words {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	statusCases := []string{}
	for _, key := range keys {
		u := words[key]
		statusCases = append(statusCases, u.CaseID)
		reasons = append(reasons, hardHold(ReasonProcessorStatusUnknown, fmt.Sprintf(
			"%s sent %q on %d of this customer's deposits; nobody has said what it means yet (case %s).",
			u.Adapter, u.Word, counts[key], u.CaseID)))
	}
	return newResult(CheckProcessorReports, reasons, Evidence{
		"open_cases":       c.ProcessorCases,
		"unknown_statuses": c.UnknownStatuses,
		"status_cases":     statusCases,
	})
}

// tradeReviews is check 14: an open trade review holds the customer's withdrawals until a person
// decides it. Never cleared by anything else.
func tradeReviews(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	var reasons []Reason
	open := []TradeReviewCase{}
	for _, r := range c.TradeReviews {
		open = append(open, r)
		where := "awaiting a reviewer"
		switch {
		case r.EscalatedTo != nil:
			where = "escalated to " + *r.EscalatedTo
		case r.Status == "under_review":
			where = "under review"
		}
		reasons = append(reasons, hold(ReasonTradeReviewOpen, fmt.Sprintf(
			"Open trade review %s (%s), opened %s.", r.CaseID[:8], where, dateOf(r.OpenedAt))))
	}
	return newResult(CheckTradeReviews, reasons, Evidence{"trade_reviews": open})
}
