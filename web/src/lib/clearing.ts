// How each kind of failing reason gets cleared, in one sentence, so a reviewer never has to guess.
// A hold can be approved anyway with a note; a block (hard stop) can't, and only clears when the
// data behind it changes, which re-runs the checks on its own.

const UPSTREAM = "Clears when the operator's platform sends the fix; the checks re-run on their own."

const HINTS: Record<string, string> = {
  kyc_not_verified: "Clears when the operator's platform reports the customer verified. Request documents to move it along.",
  account_on_hold: `The account is on hold in the operator's admin. ${UPSTREAM}`,
  account_suspended: `The account is suspended in the operator's admin. ${UPSTREAM}`,
  account_closed_for_fraud: 'The account was closed for fraud. Reject the payout.',
  deposit_pending: 'Clears when the processor reports the deposit settled; the checks re-run on their own.',
  deposit_reversed: 'The deposit was reversed. Reject, or hold while you ask the customer.',
  deposit_charged_back: 'Resolve the chargeback first (link below). Resolving it re-runs these checks.',
  winnings_from_unsettled_bet: 'Clears when the bet settles; the checks re-run on their own.',
  winnings_without_bet: `No bet backs these winnings. ${UPSTREAM}`,
  balance_ledger_mismatch: `The wallet balance and ledger disagree. ${UPSTREAM}`,
  funds_not_reserved: `The wallet hasn't reserved this payout. ${UPSTREAM}`,
  reservation_amount_mismatch: `The wallet reserved a different amount. ${UPSTREAM}`,
  reservation_released: 'The wallet released the reservation, so this payout was cancelled upstream. Reject it.',
  insufficient_funds: 'The balance is too low for this payout. Reject it.',
  payout_method_not_owned: 'The payout method belongs to someone else. Reject, or hold while you ask the customer.',
  processor_case_open: 'Resolve the processor case first (link below). Resolving it re-runs these checks.',
  processor_status_unknown: 'Say what the processor’s word means (link below). That re-runs these checks.',
  unrecognized_state: 'Clears when someone maps the unrecognised value (see the Queue). Every case it holds re-runs then.',
  check_failed_to_run: 'A check couldn’t run. Re-run the checks; if it fails again, tell ops.',
  trade_review_open: 'Decide the trade review (link below). Deciding it re-runs these checks.',
  open_risk_alert: 'Close our alert case (link below, if there is one); an alert in the operator’s own system clears when they close it. Or approve anyway with a note.',
}

export function clearingHint(code: string, overridable: boolean): string {
  if (HINTS[code]) return HINTS[code]
  return overridable
    ? 'Approve anyway with a note saying why this doesn’t apply, or hold or reject.'
    : `Can't be overridden. ${UPSTREAM}`
}
