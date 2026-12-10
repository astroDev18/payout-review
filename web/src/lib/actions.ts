// How account actions read on every screen: the action in words, who may approve it, and where
// its write-back to the operator's admin stands.
import type { components } from '@/api/schema'

export type AccountActionSummary = components['schemas']['AccountActionSummary']
export type AccountActionPage = components['schemas']['AccountActionPage']
export type AccountActionProposed = components['schemas']['AccountActionProposed']
export type AccountFinding = components['schemas']['AccountFinding']
export type WriteBackHealth = components['schemas']['WriteBackHealth']
export type WriteBackFailure = components['schemas']['WriteBackFailure']

const FLAG_WORDS: Record<string, string> = {
  financial_integrity: 'Financial integrity', qr_never: 'QR never', bonus_abuse: 'Bonus abuse',
  responsible_gaming: 'Responsible gaming', self_excluded: 'Self-excluded', cooling_off: 'Cooling off',
  sar_filed: 'SAR filed', sar_watch: 'SAR watch',
}
export const flagWord = (flag: string) => FLAG_WORDS[flag] ?? flag.charAt(0).toUpperCase() + flag.slice(1).replaceAll('_', ' ')

// The flags offered when proposing, grouped by who approves them.
export const FLAG_OPTIONS = [
  { value: 'financial_integrity', label: 'Financial integrity' },
  { value: 'qr_never', label: 'QR never' },
  { value: 'bonus_abuse', label: 'Bonus abuse' },
  { value: 'responsible_gaming', label: 'Responsible gaming (Compliance approves)' },
  { value: 'self_excluded', label: 'Self-excluded (Compliance approves)' },
  { value: 'cooling_off', label: 'Cooling off (Compliance approves)' },
  { value: 'sar_watch', label: 'SAR watch (Compliance approves)' },
  { value: 'sar_filed', label: 'SAR filed (Compliance approves)' },
]

export const ACTION_OPTIONS = [
  { value: 'restrict', label: 'Restrict the account' },
  { value: 'unrestrict', label: 'Lift a restriction' },
  { value: 'add_flag', label: 'Add a flag' },
  { value: 'add_note', label: 'Add a note in the admin' },
]

export function actionWord(a: { action: string; flag?: string | null; bonus_id?: string | null }): string {
  switch (a.action) {
    case 'restrict': return 'Restrict the account'
    case 'unrestrict': return 'Lift the restriction'
    case 'add_flag': return `Add flag: ${flagWord(a.flag ?? '')}`
    case 'add_note': return 'Add a note'
    case 'reject_withdrawals': return 'Reject pending withdrawals'
    case 'void_promo': return `Void promo bonus ${a.bonus_id ?? ''}`.trim()
    default: return a.action
  }
}

export const CATEGORY_WORDS: Record<string, string> = {
  standard: 'Standard', responsible_gaming: 'Responsible gaming', sar: 'SAR-related', withdrawals: 'Rejects withdrawals',
}

const ROLE_WORDS: Record<string, string> = { reviewer: 'a reviewer', ops_admin: 'ops', finance_compliance: 'Compliance' }
export const approverWords = (roles: string[]) => roles.map((r) => ROLE_WORDS[r] ?? r).join(' or ')

// Where the change stands in the operator's admin. Only the admin's confirmed answer, or a named
// person in manual mode, makes it "applied".
export const WRITE_BACK_WORDS: Record<string, string> = {
  pending: 'Sending to the admin', applied: 'Applied in the admin', already_in_state: 'Already so in the admin',
  customer_closed: 'Account closed in the admin', failed: 'Write-back failed', awaiting_person: 'Waiting for a person to apply it',
}
export type Tone = 'success' | 'attention' | 'danger' | 'neutral'
export const WRITE_BACK_TONES: Record<string, Tone> = {
  pending: 'attention', applied: 'success', already_in_state: 'success', customer_closed: 'danger', failed: 'danger', awaiting_person: 'attention',
}
