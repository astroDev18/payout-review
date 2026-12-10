import { Lock } from 'lucide-react'
import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { statusWord } from '@/lib/format'

type Tone = 'success' | 'attention' | 'danger' | 'neutral'

const tones: Record<Tone, string> = {
  success: 'bg-success-soft text-success-ink',
  attention: 'bg-attention-soft text-attention-ink',
  danger: 'bg-danger-soft text-danger-ink',
  neutral: 'bg-muted text-muted-foreground',
}

const outlineTones: Record<Tone, string> = {
  success: 'border-success text-success-ink',
  attention: 'border-attention text-attention-ink',
  danger: 'border-danger text-danger-ink',
  neutral: 'border-border text-muted-foreground',
}

export function Pill({ tone, children, outline }: { tone: Tone; children: ReactNode; outline?: boolean }) {
  const look = outline ? `border bg-card ${outlineTones[tone]}` : tones[tone]
  return <span className={cn('inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs font-medium whitespace-nowrap', look)}>{children}</span>
}

const recommendationTone: Record<string, Tone> = { approve: 'success', hold: 'attention', reject: 'danger' }
const recommendationWord: Record<string, string> = { approve: 'Clear to approve', hold: 'Hold', reject: 'Reject' }

export function RecommendationPill({ outcome }: { outcome: string | null | undefined }) {
  if (!outcome) return <Pill tone="neutral">No checks</Pill>
  return <Pill tone={recommendationTone[outcome] ?? 'neutral'}>{recommendationWord[outcome] ?? outcome}</Pill>
}

const statusTone: Record<string, Tone> = {
  approved: 'success', paid: 'success', submitted: 'success', resolved: 'success', accepted: 'success', applied: 'success',
  matched: 'success', auto_resolved: 'success', reversed_by_processor: 'success',
  declined: 'danger', open: 'attention', proposed: 'attention',
  on_hold: 'attention', claimed: 'attention', triaging: 'attention', under_review: 'attention', escalated: 'attention',
  rejected: 'danger', failed: 'danger', written_off: 'danger',
}

export function StatusPill({ status }: { status: string }) {
  return <Pill tone={statusTone[status] ?? 'neutral'}>{statusWord(status)}</Pill>
}

export function HardStop() {
  return (
    <Pill tone="danger">
      <Lock className="size-3" aria-hidden />
      Blocks approval
    </Pill>
  )
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className="ml-1.5 rounded border border-current/30 px-1 text-xs font-medium">{children}</kbd>
}
