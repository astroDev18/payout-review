// How trade reviews read on every screen: the checks and reasons in words, and the outcomes.
import type { components } from '@/api/schema'

export type TradeReviewSummary = components['schemas']['TradeReviewSummary']
export type TradeReviewQueue = components['schemas']['TradeReviewQueue']
export type TradeReviewPage = components['schemas']['TradeReviewPage']
export type TradeCheckResult = components['schemas']['TradeCheckResult']
export type TradeRow = components['schemas']['TradeRow']
export type TradeDecidedPage = components['schemas']['TradeDecidedPage']
export type TradeRules = components['schemas']['TradeRules']
export type PromoTerms = components['schemas']['PromoTerms']

export const REASON_WORDS: Record<string, string> = {
  promo_turnover_not_met: 'Promo turnover not met',
  trade_through: 'Traded through',
  opposing_linked_positions: 'Opposing linked accounts',
  unusual_stake: 'Unusual stake',
  promo_terms_missing: 'No promo terms in force',
  promo_grant_missing: 'No bonus for the promo',
}
export const reasonWord = (code: string) => REASON_WORDS[code] ?? code

export const OUTCOME_OPTIONS = [
  { value: 'no_action', label: 'No action' },
  { value: 'void_promo', label: 'Void the promo bonus' },
  { value: 'restrict_proposed', label: 'Restrict the account' },
]
export const outcomeWord = (outcome: string) => ({
  no_action: 'No action', void_promo: 'Void promo proposed', restrict_proposed: 'Restrict proposed',
} as Record<string, string>)[outcome] ?? outcome

export const STATUS_WORDS: Record<string, string> = {
  opened: 'Opened', under_review: 'Under review', escalated: 'Escalated to ops', decided: 'Decided',
}

// What ran the checks, in words: new trades, a snapshot, or a market voiding.
export function triggerWord(trigger: string): string {
  if (trigger === 'trades') return 'New trades'
  if (trigger === 'snapshot') return 'Customer snapshot'
  if (trigger.startsWith('market_void:')) return `Market ${trigger.slice('market_void:'.length)} voided`
  return trigger
}

// Trade prices read as decimals with two places at least: 2.1 shows as 2.10.
export const price = (p: number) => p.toFixed(Math.max(2, (p.toString().split('.')[1] ?? '').length))
