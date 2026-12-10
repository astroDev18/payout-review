// Words and numbers as people read them: no codes, units always shown.

const dollars = new Intl.NumberFormat('en-US', { style: 'currency', currency: 'USD' })

export function usd(cents: number | null | undefined): string {
  return cents == null ? '—' : dollars.format(cents / 100)
}

export function ago(iso: string, now = Date.now()): string {
  const minutes = Math.max(0, Math.round((now - Date.parse(iso)) / 60000))
  if (minutes < 1) return 'just now'
  if (minutes < 60) return `${minutes}m`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}h ${minutes % 60}m`
  return `${Math.floor(hours / 24)}d ${hours % 24}h`
}

// A moment in the past, as a phrase: "just now" or "5m ago". ago() alone is a duration ("waiting 5m").
// Past an hour it rounds to the largest unit: "20h ago", "3d ago"; the exact time is on hover.
export function agoPhrase(iso: string, now = Date.now()): string {
  const minutes = Math.max(0, Math.round((now - Date.parse(iso)) / 60000))
  if (minutes < 1) return 'just now'
  if (minutes < 60) return `${minutes}m ago`
  const hours = Math.floor(minutes / 60)
  return hours < 24 ? `${hours}h ago` : `${Math.floor(hours / 24)}d ago`
}

export function exactTime(iso: string): string {
  return new Date(iso).toLocaleString('en-US', { dateStyle: 'medium', timeStyle: 'short' })
}

export function minutesSince(iso: string, now = Date.now()): number {
  return (now - Date.parse(iso)) / 60000
}

// Display only: the real overdue rule is the policy's QueueOverdueAfter, applied by the API.
export const QUEUE_SLA_MINUTES = 120

// How a wait reads in the queue. Amber is past the SLA; red is kept for waits over a day, so it
// still means something when it appears. "near" is the last 30 minutes before the SLA.
export type WaitState = 'within' | 'near' | 'overdue' | 'stale'
export const NEAR_SLA_MINUTES = 30
export const STALE_WAIT_MINUTES = 24 * 60

export function waitState(iso: string, now = Date.now()): WaitState {
  const minutes = minutesSince(iso, now)
  if (minutes > STALE_WAIT_MINUTES) return 'stale'
  if (minutes > QUEUE_SLA_MINUTES) return 'overdue'
  if (minutes > QUEUE_SLA_MINUTES - NEAR_SLA_MINUTES) return 'near'
  return 'within'
}

const STATUS_WORDS: Record<string, string> = {
  received: 'Received', queued: 'In queue', claimed: 'In review', on_hold: 'On hold',
  approved: 'Approved', rejected: 'Rejected', submitted: 'Sent to provider', paid: 'Paid', failed: 'Payment failed',
  declined: 'Declined', under_review: 'Under review', resolved: 'Resolved', written_off: 'Written off',
  open: 'Open', triaging: 'Triaging', actioned: 'Actioned', dismissed: 'Dismissed',
  proposed: 'Proposed', applied: 'Applied', requested: 'Requested', accepted: 'Accepted', expired: 'Expired',
  opened: 'Opened', escalated: 'Escalated', decided: 'Decided', withdrawn: 'Withdrawn',
  action_proposed: 'Proposed', action_refused: 'Opposite action refused', action_approved: 'Approved', action_rejected: 'Rejected',
  write_back_attempted: 'Write-back attempt failed', write_back_applied: 'Applied in the admin', write_back_failed: 'Write-back failed',
  write_back_confirmed_manually: 'Applied by hand', account_mismatch_found: 'Admin differs from approval',
  matched: 'Matched', auto_resolved: 'Closed by the event', reversed_by_processor: 'Reversed by processor',
  unknown_status: 'Word not mapped', refused_out_of_order: 'Refused: out of order', no_change: 'No change',
  unmatched: 'Matched nothing', status_map_published: 'Mapping published', processor_event: 'Processor event',
}
// Unmapped upstream words read as a sentence ("charged_back" -> "Charged back"), never as a code.
export const statusWord = (status: string) =>
  STATUS_WORDS[status] ?? status.charAt(0).toUpperCase() + status.slice(1).replaceAll('_', ' ')

const CASE_TYPES: Record<string, string> = {
  withdrawal: 'Withdrawal', chargeback: 'Chargeback', decline: 'Declined payment', alert: 'Alert',
  account_action: 'Account action', document_request: 'Document request', trade_review: 'Trade review',
  processor_unmatched: 'Unmatched processor row', processor_status_unknown: 'Unknown processor status',
  processor_issue: 'Processor issue', write_back_failed: 'Write-back failed', document_overdue: 'Documents overdue',
}
export const caseTypeWord = (type: string) => CASE_TYPES[type] ?? type

const CHECK_TITLES: Record<string, string> = {
  account_standing: 'Account standing', source_of_funds: 'Source of funds', winnings_settled: 'Winnings settled',
  balance_integrity: 'Balance matches ledger', funds_reserved: 'Funds reserved by wallet',
  payout_destination: 'Payout destination', name_match: 'Name on payout method',
  deposit_then_withdraw: 'Deposit, then straight out', linked_accounts: 'Shared card, bank or device',
  velocity: 'Size and speed', bonus_wagering: 'Bonus wagering', risk_alerts: 'Open risk alerts',
  processor_reports: 'What the processors report',
  trade_reviews: 'Open trade reviews',
}
export const checkTitle = (check: string) => CHECK_TITLES[check] ?? check

// Statuses where the case is finished: nothing more for a person to do.
export const FINAL_STATUSES = new Set(['approved', 'rejected', 'submitted', 'paid', 'failed', 'resolved', 'written_off', 'actioned', 'dismissed', 'applied', 'accepted', 'expired', 'decided', 'matched', 'auto_resolved', 'reversed_by_processor'])

// A threshold in its own unit, as a person reads it: money in dollars, durations in words.
export function thresholdValue(value: number, unit: string): string {
  switch (unit) {
    case 'cents': return usd(value)
    case 'percent': return `${value}%`
    case 'multiple': return `${value}×`
    case 'count': return String(value)
    case 'minutes': return value % 60 === 0 ? plural(value / 60, 'hour') : plural(value, 'minute')
    case 'hours': return value % 24 === 0 ? plural(value / 24, 'day') : plural(value, 'hour')
    case 'days': return plural(value, 'day')
    default: return String(value)
  }
}

export const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`

// A rules version as people say it: "Version 3", or the built-in set that applies until ops
// publishes one (its label is a date, e.g. 2026-11-25.1).
export function versionName(label: string): string {
  const match = /\.v(\d+)$/.exec(label)
  return match ? `Version ${match[1]}` : 'Built-in rules'
}
