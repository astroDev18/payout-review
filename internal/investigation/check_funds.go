package investigation

import (
	"fmt"

	"payoutreview/internal/db"
)

// sourceOfFunds is check 2: every deposit since the last payout is settled. Money that came in
// fraudulently can't go out, so a reversal or chargeback is a reject.
func sourceOfFunds(c CustomerContext, w Candidate, _ Policy) CheckResult {
	since := c.lastPaidBefore(w.RequestedAt)
	var reasons []Reason
	var funding []map[string]any
	for _, deposit := range c.Deposits {
		if (since != nil && !deposit.CreatedAt.After(*since)) || deposit.CreatedAt.After(w.RequestedAt) {
			continue
		}
		funding = append(funding, map[string]any{
			"id": deposit.ID, "amount_cents": deposit.AmountCents, "status": deposit.Status,
		})
		described := fmt.Sprintf(
			"Deposit %s of %s on %s",
			deposit.ID,
			usd(deposit.AmountCents),
			dateOf(deposit.CreatedAt),
		)
		status, ok := parseDeposit(deposit.Status)
		switch {
		case !ok:
			reasons = append(reasons, unrecognized(described+": status", "deposit status", "deposit:"+deposit.ID, deposit.Status))
		case status == depositPending:
			reasons = append(reasons, hold(ReasonDepositPending, described+" has not settled."))
		case status == depositReversed:
			reasons = append(reasons, reject(ReasonDepositReversed, described+" was reversed."))
		case status == depositChargedBack:
			reasons = append(reasons, reject(ReasonDepositChargedBack, described+" was charged back."))
		}
	}

	return newResult(CheckSourceOfFunds, reasons, Evidence{
		"funding_window_starts_after": since, // null when the customer has never been paid.
		"deposits":                    funding,
	})
}

// winningsSettled is check 3: every winnings credit comes from a settled bet. Winnings from an
// open bet mean the balance isn't final yet.
func winningsSettled(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	bets := make(map[string]db.Bet, len(c.Bets))
	for _, bet := range c.Bets {
		bets[bet.ID] = bet
	}
	var reasons []Reason
	credits := 0
	for _, entry := range c.Ledger {
		if entry.Kind != string(ledgerWinnings) {
			continue
		}
		credits++
		credited := fmt.Sprintf("Winnings of %s (ledger entry %d)", usd(entry.AmountCents), entry.ID)
		var bet db.Bet
		var found bool
		if entry.BetID != nil {
			bet, found = bets[*entry.BetID]
		}
		if !found {
			reasons = append(
				reasons,
				hardHold(ReasonWinningsWithoutBet, credited+" names no bet we can find."),
			)
			continue
		}
		status, ok := parseBet(bet.Status)
		switch {
		case !ok:
			reasons = append(reasons, unrecognized("Bet "+bet.ID+" status", "bet status", "bet:"+bet.ID, bet.Status))
		case status != betSettled:
			reasons = append(reasons, hold(ReasonWinningsFromUnsettledBet,
				fmt.Sprintf("%s came from bet %s, which is %s, not settled.", credited, bet.ID, status)))
		}
	}
	return newResult(CheckWinningsSettled, reasons, Evidence{"winnings_credits": credits})
}

// balanceIntegrity is check 4: the stored balance equals the sum of ledger entries. A mismatch
// is a hard stop, as is any ledger entry of a kind we don't recognize.
func balanceIntegrity(c CustomerContext, _ Candidate, _ Policy) CheckResult {
	balance := c.Customer.BalanceCents
	total := ledgerTotal(c.Ledger)
	var reasons []Reason
	for _, entry := range c.Ledger {
		if _, ok := parseLedgerKind(entry.Kind); !ok {
			reasons = append(reasons, unrecognized(fmt.Sprintf("Ledger entry %d kind", entry.ID), "ledger entry kind", fmt.Sprintf("ledger:%d", entry.ID), entry.Kind))
		}
	}
	if balance != total {
		reasons = append(reasons, hardHold(ReasonBalanceLedgerMismatch, fmt.Sprintf(
			"Stored balance is %s but ledger entries sum to %s (off by %s).",
			usd(balance), usd(total), usd(balance-total))))
	}
	return newResult(CheckBalanceIntegrity, reasons, Evidence{
		"balance_cents":      balance,
		"ledger_total_cents": total,
		"ledger_entries":     len(c.Ledger),
	})
}

// fundsReserved is an added check: the wallet reserved exactly this amount when the withdrawal
// was requested, and still holds it. That reserve is what stops two withdrawals spending one balance.
func fundsReserved(c CustomerContext, w Candidate, _ Policy) CheckResult {
	var reserved int64
	released := false
	for _, entry := range c.Ledger {
		if entry.WithdrawalReference == nil || *entry.WithdrawalReference != w.ExternalReference {
			continue
		}
		switch entry.Kind {
		case string(ledgerWithdrawalReserve):
			reserved -= entry.AmountCents // Reserves are debits, stored negative.
		case string(ledgerWithdrawalRelease):
			released = true
		}
	}

	var reasons []Reason
	switch {
	case reserved == 0:
		reasons = append(reasons, hardHold(ReasonFundsNotReserved,
			fmt.Sprintf("The wallet holds no reserve for withdrawal %s.", w.ExternalReference)))
	case released:
		reasons = append(reasons, hardHold(ReasonReservationReleased,
			"The wallet has already released this withdrawal's reserved funds."))
	case reserved != w.AmountCents:
		reasons = append(reasons, hardHold(ReasonReservationAmountMismatch, fmt.Sprintf(
			"The wallet reserved %s, but the withdrawal is for %s.", usd(reserved), usd(w.AmountCents))))
	}

	// The reserve is already in the ledger, so a negative total means the customer overdrew.
	total := ledgerTotal(c.Ledger)
	if total < 0 {
		reasons = append(reasons, reject(ReasonInsufficientFunds,
			fmt.Sprintf("After reserving this withdrawal the ledger balance is %s.", usd(total))))
	}
	return newResult(CheckFundsReserved, reasons, Evidence{
		"reserved_cents":     reserved,
		"released":           released,
		"ledger_total_cents": total,
	})
}

func ledgerTotal(entries []db.LedgerEntry) int64 {
	var total int64
	for _, entry := range entries {
		total += entry.AmountCents
	}
	return total
}
