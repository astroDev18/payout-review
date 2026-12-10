import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, ArrowRight, BookOpenCheck, ChevronDown, ChevronRight, CircleAlert, FileText, History, RefreshCw, Users } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, Navigate, useParams, useLocation } from 'react-router'
import {
  api, ApiError, currentUser, type CaseDetail, type CheckResult, type Investigation, type Reason, type ReasonProcedure,
} from '@/api/client'
import { ProcedureLines } from '@/components/procedure'
import { ProposeAction } from '@/pages/account-actions'
import { canRequestDocuments, RequestDocuments } from '@/pages/documents'
import { AlertCase } from '@/pages/alerts'
import { ProcessorCase } from '@/pages/processor-case'
import { ErrorState, SkeletonRows } from '@/components/states'
import { HardStop, Kbd, Pill, RecommendationPill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Textarea } from '@/components/ui/textarea'
import { ago, caseTypeWord, checkTitle, exactTime, statusWord, usd, versionName } from '@/lib/format'
import { clearingHint } from '@/lib/clearing'
import { cn } from '@/lib/utils'
import { AgentPanel } from '@/components/agent-panel'

export function CasePage() {
  const { id = '' } = useParams()
  const onAlerts = useLocation().pathname.startsWith('/alerts/')
  const { data, error, isPending } = useQuery({
    queryKey: ['case', id],
    queryFn: () => api<CaseDetail>('GET', `/cases/${id}`),
  })
  return (
    <div className="flex flex-col gap-4">
      <Link to={onAlerts ? '/alerts' : '/'} className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> {onAlerts ? 'Alerts' : 'Queue'}
      </Link>
      {isPending ? <Card><SkeletonRows rows={8} /></Card>
        : error ? <Card><ErrorState error={error} /></Card>
          : data.case.case_type === 'account_action' ? <Navigate to={`/account-actions/${id}`} replace />
          : data.case.case_type === 'write_back_failed' ? <Navigate to={`/write-back-failures/${id}`} replace />
          : data.case.case_type === 'document_request' ? <Navigate to={`/documents/${id}`} replace />
          : data.case.case_type === 'document_overdue' ? <Navigate to={`/document-tasks/${id}`} replace />
          : data.case.case_type === 'trade_review' ? <Navigate to={`/trade-reviews/${id}`} replace />
          : data.withdrawal ? <WithdrawalCase detail={data} w={data.withdrawal} />
            : data.alert && !onAlerts ? <Navigate to={`/alerts/${id}`} replace />
            : data.alert ? <AlertCase detail={data} a={data.alert} />
            : data.processor ? <ProcessorCase detail={data} p={data.processor} />
            : data.case.case_type === 'withdrawal' ? <ClaimFirst detail={data} />
              : <Card className="p-5 text-sm">This {caseTypeWord(data.case.case_type).toLowerCase()} case has no detail view yet.</Card>}
    </div>
  )
}

// An unclaimed withdrawal: reviewers see its evidence once it's theirs, so this page only claims.
function ClaimFirst({ detail }: { detail: CaseDetail }) {
  const user = currentUser()
  const queryClient = useQueryClient()
  const claim = useMutation({
    mutationFn: () => api('POST', `/cases/${detail.case.id}/claim`),
    onSuccess: () => queryClient.invalidateQueries(),
  })
  const canClaim = user.role === 'reviewer' && detail.case.status === 'queued'
  const run = useRef(claim.mutate)
  run.current = claim.mutate
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() !== 'c' || !canClaim || event.metaKey || event.ctrlKey) return
      event.preventDefault()
      run.current()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [canClaim])
  return (
    <Card className="items-start gap-3 p-6">
      <h1 className="text-lg font-semibold">{caseTypeWord(detail.case.case_type)} for {detail.case.customer_id}</h1>
      <p className="max-w-xl text-sm text-muted-foreground">
        Waiting {ago(detail.case.opened_at)}. Claim it to see the evidence and decide: a case's details open to the
        reviewer who owns it, so no one picks cases by their contents.
      </p>
      {canClaim && <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim case<Kbd>C</Kbd></Button>}
      {claim.error && <p className="text-sm text-danger-ink" role="alert">{claim.error.message}</p>}
    </Card>
  )
}

function WithdrawalCase({ detail, w }: { detail: CaseDetail; w: Investigation }) {
  const rec = w.recommendation
  const failing = rec?.checks.filter((c) => c.outcome !== 'pass') ?? []
  const passing = rec?.checks.filter((c) => c.outcome === 'pass') ?? []
  const hardStops = failing.flatMap((c) => c.reasons).filter((r) => !r.overridable)

  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <div className="flex items-start justify-between gap-6">
          <div>
            <p className="text-sm text-muted-foreground">
              {caseTypeWord(detail.case.case_type)} {w.external_reference} ·{' '}
              <Link to={`/customers/${encodeURIComponent(w.customer_id)}`} className="font-medium text-link hover:underline">{w.customer.full_name} ({w.customer_id})</Link>
              {' '}· to {w.payout_method_id}
            </p>
            <div className="mt-1 flex flex-wrap items-center gap-3">
              <p className="text-3xl font-semibold">{usd(w.amount_cents)}</p>
              <span className="ml-2 text-sm text-muted-foreground">Recommended</span>
              <RecommendationPill outcome={rec?.outcome} />
              {hardStops.length > 0 && <HardStop />}
            </div>
            <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
              <Fact label="Status"><StatusPill status={w.status} /></Fact>
              <Fact label="Customer waiting"><span title={exactTime(w.customer_requested_at)}>{ago(w.customer_requested_at)}</span></Fact>
              <Fact label="Reviewer">{w.reviewer_id ?? 'Unclaimed'}</Fact>
              {rec && <Fact label="Rules">{versionName(rec.policy_version)}</Fact>}
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            {canRequestDocuments() && <RequestDocuments caseId={detail.case.id} />}
            {canPropose() && <ProposeAction caseId={detail.case.id} />}
          </div>
        </div>
      </Card>

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          {rec && rec.sar_reasons.length > 0 && (
            <div className="rounded-xl border border-danger bg-danger-soft p-4 text-sm text-danger-ink">
              <span className="font-semibold">Flagged for Compliance: possible Suspicious Activity Report.</span>{' '}
              The service flags it; a person decides whether to file.
            </div>
          )}
          {failing.length === 0 ? (
            <div className="rounded-xl border border-success bg-success-soft p-4 text-sm text-success-ink">
              <span className="font-semibold">Every check passed.</span> Approval still needs a person.
            </div>
          ) : (
            <section className="flex flex-col gap-3" aria-label="Checks that did not pass">
              <h2 className="text-sm font-semibold">{failing.length} of {rec?.checks.length} checks didn't pass</h2>
              {failing.map((check) => <CheckCard key={check.check} check={check} procedures={w.procedures} />)}
            </section>
          )}
          {/* The template summary only when the agent panel isn't shown: the agent covers the same ground. */}
          {rec?.narrative && failing.length === 0 && (
            <Section icon={<FileText className="size-4" aria-hidden />} title="Summary" note="Written from the checks above by a template, no model involved; never read back into the recommendation">
              <p className="whitespace-pre-wrap text-sm text-muted-foreground">{rec.narrative}</p>
            </Section>
          )}
          {failing.some((c) => c.reasons.some((r) => r.code === 'unrecognized_state')) && <UnrecognizedPanel caseId={detail.case.id} />}
          {failing.length > 0 && <SimilarCases w={w} />}
          {failing.length > 0 && <AgentPanel caseId={detail.case.id} />}
          <Section title={`${passing.length} checks passed`} note={passing.map((c) => checkTitle(c.check)).join(', ')}>
            <div className="flex flex-col gap-3">{passing.map((check) => <CheckCard key={check.check} check={check} />)}</div>
          </Section>
          <CustomerSections w={w} />
        </div>
        <DecisionPanel w={w} />
      </div>
    </>
  )
}

// Reviewers, ops and Compliance may propose an account action from any case with a customer.
export const canPropose = () => ['reviewer', 'ops_admin', 'finance_compliance'].includes(currentUser().role)

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex items-center gap-2">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-medium">{children}</span>
    </div>
  )
}

function CheckCard({ check, procedures = [] }: { check: CheckResult; procedures?: ReasonProcedure[] }) {
  const passed = check.outcome === 'pass'
  return (
    <Card className={cn('gap-3 p-4', !passed && 'border-l-4', check.outcome === 'reject' && 'border-l-danger', check.outcome === 'hold' && 'border-l-attention')}>
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-semibold">{checkTitle(check.check)}</h3>
        <Pill tone={passed ? 'success' : check.outcome === 'reject' ? 'danger' : 'attention'}>
          {passed ? 'Passed' : check.outcome === 'reject' ? 'Reject' : 'Hold'}
        </Pill>
      </div>
      {check.reasons.length > 0 && (
        <ul className="flex flex-col gap-3">
          {groupByCode(check.reasons).map((group) => (
            <ReasonGroup key={group[0].code} reasons={group} procedure={procedures.find((p) => p.reason_code === group[0].code)} />
          ))}
        </ul>
      )}
      <ProcessorCaseLinks evidence={check.evidence} />
      {/* A failing check's reasons already say what the data shows; the raw values open on request. */}
      {passed ? <Evidence evidence={check.evidence} /> : (
        <details className="group text-xs">
          <summary className="flex w-fit cursor-pointer list-none items-center gap-1 text-muted-foreground hover:text-foreground [&::-webkit-details-marker]:hidden">
            <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden /> The data behind this
          </summary>
          <div className="mt-2"><Evidence evidence={check.evidence} /></div>
        </details>
      )}
    </Card>
  )
}

type LinkedCase = { case_id: string; kind?: string; status?: string; deposit_id: string }

// The processor cases behind a failing check, one link each: where the chargeback is resolved or
// an unknown word is given its meaning, which is what lifts this block.
function ProcessorCaseLinks({ evidence }: { evidence: Record<string, unknown> }) {
  const disputes = (evidence?.open_cases as LinkedCase[] | null) ?? []
  const unknown = (evidence?.unknown_statuses as LinkedCase[] | null) ?? []
  const trades = (evidence?.trade_reviews as { case_id: string }[] | null) ?? []
  const alerts = (evidence?.alert_cases as { case_id: string; kind: string }[] | null) ?? []
  const seen = new Set<string>()
  const links = [
    ...unknown.map((u) => ({ to: `/cases/${u.case_id}`, id: u.case_id, text: `Unknown processor status “${u.status}”: open it to see the evidence and say what it means` })),
    ...disputes.map((d) => ({ to: `/cases/${d.case_id}`, id: d.case_id, text: `${caseTypeWord(d.kind === 'decline' ? 'decline' : 'chargeback')} on deposit ${d.deposit_id}: open the case` })),
    ...trades.map((t) => ({ to: `/trade-reviews/${t.case_id}`, id: t.case_id, text: `Decide trade review ${t.case_id.slice(0, 8)}` })),
    ...alerts.map((a) => ({ to: `/alerts/${a.case_id}`, id: a.case_id, text: `Close alert case ${a.case_id.slice(0, 8)} (${a.kind.replaceAll('_', ' ')})` })),
  ].filter((l) => l.id && !seen.has(l.id) && seen.add(l.id))
  if (links.length === 0) return null
  return (
    <Capped className="gap-1 text-sm" noun="case" items={links.map((l) => (
      <li key={l.id}>
        <Link to={l.to} className="inline-flex items-center gap-1 font-medium text-link hover:underline">
          {l.text}<ArrowRight className="size-3.5" aria-hidden />
        </Link>
      </li>
    ))} />
  )
}

// A list that shows its first few items and folds the rest behind "N more", so a customer with
// dozens of open alerts reads as one point, not a wall of near-identical lines.
function Capped({ items, noun, className, limit = 3 }: { items: ReactNode[]; noun: string; className?: string; limit?: number }) {
  // Folding a single item saves nothing, so the cap only applies past limit + 1.
  const shown = items.length > limit + 1 ? items.slice(0, limit) : items
  const rest = items.slice(shown.length)
  return (
    <ul className={cn('flex flex-col', className)}>
      {shown}
      {rest.length > 0 && (
        <li>
          <details className="group">
            <summary className="flex w-fit cursor-pointer list-none items-center gap-1 text-xs text-muted-foreground hover:text-foreground [&::-webkit-details-marker]:hidden">
              <ChevronRight className="size-3.5 transition-transform group-open:rotate-90" aria-hidden />
              <span className="group-open:hidden">{rest.length} more like these ({items.length} {noun}s in all)</span>
              <span className="hidden group-open:inline">Show fewer</span>
            </summary>
            <ul className={cn('mt-1 flex flex-col', className)}>{rest}</ul>
          </details>
        </li>
      )}
    </ul>
  )
}

// Reasons of one kind, in the order given: a check can give the same reason several times (one per
// linked customer, say), and repeating its pill and procedure each time buries the point.
function groupByCode(reasons: Reason[]): Reason[][] {
  const groups = new Map<string, Reason[]>()
  for (const r of reasons) groups.set(r.code, [...(groups.get(r.code) ?? []), r])
  return [...groups.values()]
}

// "Shares a device (X) with customer A." and "... with customer B." read as one line naming A and B.
// Messages that don't end that way are kept as they are.
function mergeByCustomer(messages: string[]): string[] {
  const merged = new Map<string, string[]>()
  for (const m of messages) {
    const match = /^(.* with customer) (\S+)\.$/.exec(m)
    const key = match ? match[1] : m
    merged.set(key, [...(merged.get(key) ?? []), ...(match ? [match[2]] : [])])
  }
  return [...merged.entries()].map(([prefix, ids]) => {
    if (ids.length === 0) return prefix
    if (ids.length === 1) return `${prefix} ${ids[0]}.`
    return `${prefix.replace(/ with customer$/, ' with customers')} ${ids.slice(0, -1).join(', ')} and ${ids[ids.length - 1]}.`
  })
}

// One kind of failing reason: whether it can be overridden, each instance, and its written procedure
// once, or a flag that there is none.
function ReasonGroup({ reasons, procedure }: { reasons: Reason[]; procedure?: ReasonProcedure }) {
  const first = reasons[0]
  return (
    <li className="flex flex-col gap-2 text-sm">
      <div className="flex items-start gap-2">
        <span className="shrink-0">{first.overridable ? <Pill tone="attention">Reviewer can override</Pill> : <HardStop />}</span>
        {(() => {
          const lines = mergeByCustomer(reasons.map((r) => r.message))
          return lines.length === 1 ? <span>{lines[0]}</span> : (
            <div className="flex flex-col gap-1">
              <Capped className="gap-1" noun="reason" items={lines.map((line) => <li key={line}>{line}</li>)} />
            </div>
          )
        })()}
      </div>
      <p className="ml-1 text-xs text-muted-foreground"><span className="font-medium text-foreground">To clear:</span> {clearingHint(first.code, first.overridable)}</p>
      {procedure?.procedure ? (
        // Closed by default, showing what to verify; the full four lines open on a click.
        <details className="group ml-1 rounded-md border-l-2 border-brand bg-brand-soft/50 px-3 py-2">
          <summary className="flex cursor-pointer list-none items-center gap-1.5 text-xs [&::-webkit-details-marker]:hidden">
            <BookOpenCheck className="size-3.5 shrink-0 text-brand-ink" aria-hidden />
            <span className="font-medium text-brand-ink">Procedure</span>
            <span className="min-w-0 truncate text-muted-foreground group-open:hidden">· Verify: {procedure.procedure.verify}</span>
            <ChevronDown className="ml-auto size-3.5 shrink-0 text-brand-ink transition-transform group-open:rotate-180" aria-hidden />
          </summary>
          <div className="mt-2"><ProcedureLines procedure={procedure.procedure} compact /></div>
        </details>
      ) : procedure && (
        <p className="ml-1 text-xs text-muted-foreground"><Pill tone="neutral" outline>No written procedure</Pill> Ask ops to write one; for now, use your judgment and say why in the note.</p>
      )}
    </li>
  )
}

// How colleagues decided cases that gave the same reasons. Context only: it never changes the recommendation.
function SimilarCases({ w }: { w: Investigation }) {
  const similar = w.similar_cases
  return (
    <Section icon={<Users className="size-4" aria-hidden />} title="Similar past cases" note={similar.length ? `${similar.length} decided with the same reasons` : 'None decided yet with these reasons'}>
      {similar.length === 0 ? <p className="text-sm text-muted-foreground">None yet.</p> : (
        <ul className="flex flex-col divide-y text-sm">
          {similar.map((c) => (
            <li key={c.case_id} className="flex items-start justify-between gap-4 py-2">
              <div className="min-w-0">
                <Link to={`/cases/${c.case_id}`} className="font-medium text-link hover:underline">{c.external_reference}</Link>
                <span className="text-muted-foreground"> · {c.decided_by ?? 'signed policy'} · {exactTime(c.decided_at)}</span>
                {c.note && <p className="text-muted-foreground">“{c.note}”</p>}
              </div>
              <StatusPill status={c.outcome === 'approve' ? 'approved' : 'rejected'} />
            </li>
          ))}
        </ul>
      )}
    </Section>
  )
}

const ISO_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}/

// A check's evidence as plain rows: money as dollars, lists joined, names in words.
function Evidence({ evidence }: { evidence: Record<string, unknown> }) {
  const rows = Object.entries(evidence ?? {})
  if (rows.length === 0) return null
  const show = (key: string, value: unknown): string => {
    if (value === null || value === undefined) return '—'
    if (key.endsWith('_cents') && typeof value === 'number') return usd(value)
    if (typeof value === 'string' && ISO_TIME.test(value)) return exactTime(value)
    if (Array.isArray(value)) {
      if (value.length === 0) return 'None'
      // A list of records, such as deposits: each field formatted by its own name.
      return value.map((v) => (v && typeof v === 'object'
        ? Object.entries(v).map(([k, x]) => show(k, x)).join(' · ')
        : show(key, v))).join('; ')
    }
    if (typeof value === 'object') return Object.entries(value).map(([k, x]) => `${k.replaceAll('_', ' ')}: ${show(k, x)}`).join(', ')
    return String(value)
  }
  return (
    <dl className="grid grid-cols-3 gap-x-4 gap-y-1 rounded-md bg-muted px-3 py-2 text-xs">
      {rows.map(([key, value]) => (
        <div key={key} className="contents">
          <dt className="text-muted-foreground">{key.replaceAll('_', ' ')}</dt>
          <dd className="col-span-2 break-words">{show(key, value)}</dd>
        </div>
      ))}
    </dl>
  )
}

function Section({ title, note, icon, children, defaultOpen = false }: { title: string; note?: string; icon?: ReactNode; children: ReactNode; defaultOpen?: boolean }) {
  return (
    <Collapsible className="rounded-xl border bg-card" defaultOpen={defaultOpen}>
      <CollapsibleTrigger className="group flex w-full items-center gap-2 px-4 py-3 text-left focus-visible:outline-2 focus-visible:outline-ring">
        <ChevronRight className="size-4 shrink-0 text-subtle transition-transform group-data-panel-open:rotate-90" aria-hidden />
        {icon}
        <span className="shrink-0 text-sm font-semibold">{title}</span>
        {note && <span className="min-w-0 truncate text-xs text-muted-foreground">{note}</span>}
      </CollapsibleTrigger>
      <CollapsibleContent className="border-t px-4 py-3">{children}</CollapsibleContent>
    </Collapsible>
  )
}

function CustomerSections({ w }: { w: Investigation }) {
  const c = w.customer
  return (
    <>
      <Section title="Customer" note={`${c.full_name} · customer since ${new Date(c.customer_since).toLocaleDateString('en-US', { month: 'short', year: 'numeric' })}`}>
        <dl className="grid grid-cols-4 gap-4 text-sm">
          <div><dt className="text-xs text-muted-foreground">Identity check</dt><dd className="font-medium">{statusWord(c.kyc_status)}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Account</dt><dd className="font-medium">{statusWord(c.account_status)}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Wallet balance</dt><dd className="font-medium">{usd(c.balance_cents)}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Customer since</dt><dd className="font-medium">{new Date(c.customer_since).toLocaleDateString('en-US', { dateStyle: 'medium' })}</dd></div>
        </dl>
      </Section>
      <Section title="Recent deposits" note={`${c.recent_deposits.length} shown`}>
        <MiniTable head={['Deposit', 'Amount', 'Status', 'Method', 'When']} rows={c.recent_deposits.map((d) => [d.id, usd(d.amount_cents), statusWord(d.status), d.payment_method_id, exactTime(d.created_at)])} />
      </Section>
      <Section title="Earlier withdrawals" note={`${c.recent_withdrawals.length} shown`}>
        <MiniTable head={['Reference', 'Amount', 'Status', 'Asked']} rows={c.recent_withdrawals.map((x) => [x.reference, usd(x.amount_cents), statusWord(x.status), exactTime(x.requested_at)])} />
      </Section>
    </>
  )
}

function MiniTable({ head, rows }: { head: string[]; rows: string[][] }) {
  if (rows.length === 0) return <p className="text-sm text-muted-foreground">None.</p>
  return (
    <table className="w-full text-sm">
      <thead><tr>{head.map((h) => <th key={h} className="pb-2 text-left text-xs font-medium text-muted-foreground">{h}</th>)}</tr></thead>
      <tbody>{rows.map((row) => <tr key={row[0]} className="border-t">{row.map((cell, i) => <td key={i} className="py-1.5">{cell}</td>)}</tr>)}</tbody>
    </table>
  )
}

// The decision panel: one primary action at a time, and the API still refuses anything not allowed.
function DecisionPanel({ w }: { w: Investigation }) {
  const user = currentUser()
  const queryClient = useQueryClient()
  const [note, setNote] = useState('')
  const noteRef = useRef<HTMLTextAreaElement>(null)
  const rec = w.recommendation
  const mine = w.reviewer_id === user.id
  const isReviewer = user.role === 'reviewer'
  const override = rec?.outcome !== 'approve'
  const firstHardStop = rec?.checks.flatMap((c) => c.reasons).find((r) => !r.overridable)

  const action = useMutation({
    mutationFn: ({ path, body }: { path: string; body?: unknown }) => api('POST', path, body),
    onSuccess: () => {
      setNote('')
      return queryClient.invalidateQueries()
    },
  })
  const run = (path: string, body?: unknown) => action.mutate({ path, body })
  const claim = () => run(`/cases/${w.id}/claim`)
  // The procedure versions on screen go with the decision; if one changed since, the API refuses it.
  const shown = w.procedures.flatMap((p) => (p.procedure ? [p.procedure.id] : []))
  const approve = () => run(`/reviewer/withdrawals/${w.id}/decision`, { outcome: 'approve', recommendation_id: rec?.id, procedure_version_ids: shown, ...(note.trim() ? { note } : {}) })
  const reject = () => run(`/reviewer/withdrawals/${w.id}/decision`, { outcome: 'reject', recommendation_id: rec?.id, procedure_version_ids: shown, note })
  const hold = () => run(`/reviewer/withdrawals/${w.id}/hold`, { note })
  const release = () => run(`/reviewer/withdrawals/${w.id}/release`)
  // After clearing a cause elsewhere (an alert closed, a trade review decided), or to pick up new data.
  const rerun = () => run(`/reviewer/withdrawals/${w.id}/reinvestigate`)
  const failingReasons = rec?.checks.flatMap((c) => (c.outcome === 'pass' ? [] : c.reasons)) ?? []
  const holds = new Set(failingReasons.filter((r) => r.overridable).map((r) => r.code)).size
  const blocks = new Set(failingReasons.filter((r) => !r.overridable).map((r) => r.code)).size

  const canClaim = isReviewer && w.status === 'queued'
  const deciding = isReviewer && mine && w.status === 'claimed'
  const held = isReviewer && mine && w.status === 'on_hold'
  const noteMissing = note.trim() === ''

  // Single-key shortcuts, shown on the buttons; ignored while typing in the note.
  const keys = useRef({ claim, approve, reject, hold, release })
  keys.current = { claim, approve, reject, hold, release }
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.metaKey || event.ctrlKey || event.altKey) return
      if (event.target instanceof HTMLElement && event.target.closest('input, textarea, [role="dialog"]')) return
      const k = event.key.toLowerCase()
      if (k === 'c' && canClaim) keys.current.claim()
      else if (k === 'a' && deciding && w.can_be_approved && !(override && noteMissing)) keys.current.approve()
      else if (k === 'h' && deciding && !noteMissing) keys.current.hold()
      else if (k === 'r' && deciding && !noteMissing) keys.current.reject()
      else if (k === 'n' && (deciding || held)) noteRef.current?.focus()
      else if (k === 'l' && held) keys.current.release()
      else return
      event.preventDefault()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [canClaim, deciding, held, override, noteMissing, w.can_be_approved])

  return (
    <Card className="sticky top-6 gap-4 p-5 shadow-sm">
      <h2 className="text-sm font-semibold">Decision</h2>

      {w.decision ? (
        <div className="flex flex-col gap-2 text-sm">
          <StatusPill status={w.decision.outcome === 'approve' ? 'approved' : 'rejected'} />
          <p>By {w.decision.decided_by ?? `signed policy #${w.decision.approved_under_policy}`}, {exactTime(w.decision.decided_at)}.</p>
          {w.decision.note && <p className="rounded-md bg-muted p-3 text-muted-foreground">“{w.decision.note}”</p>}
          <p className="text-xs text-muted-foreground">Final: a decision can't be edited.</p>
        </div>
      ) : canClaim ? (
        <>
          <p className="text-sm text-muted-foreground">Claim this case to review it. While it's yours, no one else can decide it.</p>
          <Button onClick={claim} disabled={action.isPending}>Claim case<Kbd>C</Kbd></Button>
        </>
      ) : deciding || held ? (
        <>
          {deciding && override && <DecisionGuide holds={holds} blocks={blocks} />}
          <label className="flex flex-col gap-1.5 text-sm">
            <span className="font-medium">Note <span className="font-normal text-muted-foreground">(needed to hold, reject or override)</span><Kbd>N</Kbd></span>
            <Textarea ref={noteRef} value={note} onChange={(e) => setNote(e.target.value)} rows={3} placeholder="What you checked and why" />
          </label>
          {deciding && (
            <>
              <Button
                onClick={approve}
                disabled={action.isPending || !w.can_be_approved || (override && noteMissing)}
                className="bg-success text-primary-foreground hover:bg-success-ink"
              >
                {override ? 'Approve with override' : 'Approve'}<Kbd>A</Kbd>
              </Button>
              {!w.can_be_approved && firstHardStop && (
                <p className="text-xs text-danger-ink">Approval is blocked: {firstHardStop.message}</p>
              )}
              {w.can_be_approved && override && noteMissing && (
                <p className="text-xs text-muted-foreground">The recommendation isn't approve, so overriding needs a note.</p>
              )}
              <div className="grid grid-cols-2 gap-2">
                <Button variant="outline" onClick={hold} disabled={action.isPending || noteMissing} aria-describedby="hold-reject-why"
                  className="border-attention text-attention-ink hover:bg-attention-soft hover:text-attention-ink">Hold<Kbd>H</Kbd></Button>
                <Button variant="outline" onClick={reject} disabled={action.isPending || noteMissing} aria-describedby="hold-reject-why"
                  className="border-danger text-danger-ink hover:bg-danger-soft hover:text-danger-ink">Reject<Kbd>R</Kbd></Button>
              </div>
              {/* Says why Hold and Reject are off, so a greyed button never leaves the reviewer guessing. */}
              <p id="hold-reject-why" className="text-xs text-muted-foreground">
                {action.isPending ? 'Saving…' : noteMissing ? 'Add a note to enable Hold and Reject.' : 'Hold and Reject are ready.'}
              </p>
            </>
          )}
          {held && <Button variant="outline" onClick={release} disabled={action.isPending}>Release hold<Kbd>L</Kbd></Button>}
          {deciding && override && (
            <Button variant="ghost" size="sm" className="w-fit text-muted-foreground" onClick={rerun} disabled={action.isPending}>
              <RefreshCw className="size-3.5" aria-hidden /> Re-run the checks
            </Button>
          )}
        </>
      ) : (
        <p className="text-sm text-muted-foreground">
          {isReviewer ? `This case is ${statusWord(w.status).toLowerCase()}${w.reviewer_id ? ` with ${w.reviewer_id}` : ''}.` : 'Your role can view this case but not decide it.'}
        </p>
      )}

      {action.error && (
        <p className="rounded-md bg-danger-soft p-3 text-sm text-danger-ink" role="alert">
          {action.error instanceof ApiError ? action.error.problems.map((p) => p.message).join(' ') || action.error.message : 'The action failed.'}
        </p>
      )}

      <dl className="flex flex-col gap-2 border-t pt-4 text-xs">
        <div className="flex justify-between"><dt className="text-muted-foreground">Reviewer</dt><dd>{w.reviewer_id ?? 'Unclaimed'}</dd></div>
        <div className="flex justify-between"><dt className="text-muted-foreground">Rules version</dt><dd>{rec ? versionName(rec.policy_version) : '—'}</dd></div>
        <div className="flex justify-between"><dt className="text-muted-foreground">Checked</dt><dd>{rec ? exactTime(rec.created_at) : '—'}</dd></div>
      </dl>
      <Link to={`/cases/${w.id}/audit`} className="flex items-center gap-1.5 text-sm text-muted-foreground hover:text-foreground">
        <History className="size-4" aria-hidden /> Audit trail
      </Link>
    </Card>
  )
}

// What this case is waiting on, and the three ways it can end, so the buttons below make sense.
function DecisionGuide({ holds, blocks }: { holds: number; blocks: number }) {
  return (
    <div className="flex flex-col gap-2 rounded-md bg-muted p-3 text-xs">
      <p className="text-sm font-medium">
        {blocks > 0
          ? `${blocks} block${blocks === 1 ? '' : 's'} stop${blocks === 1 ? 's' : ''} approval${holds ? `, plus ${holds} hold${holds === 1 ? '' : 's'}` : ''}.`
          : `${holds} hold${holds === 1 ? '' : 's'}, all of which you can override.`}
      </p>
      <ul className="flex flex-col gap-1 text-muted-foreground">
        {blocks > 0
          ? <li><span className="font-medium text-foreground">Clear the blocks first</span>: each check says how. The case re-checks itself when the cause is fixed.</li>
          : <li><span className="font-medium text-foreground">Approve with override</span>: a note on why the holds don't stop this payout.</li>}
        <li><span className="font-medium text-foreground">Hold</span>: waiting on something (documents, the customer). Release it later.</li>
        <li><span className="font-medium text-foreground">Reject</span>: this payout won't be paid.</li>
      </ul>
    </div>
  )
}

// The evidence for an unrecognised value: when the word was first seen, how many other open cases
// it holds, and what the record said before. The cause is investigated once, from the queue.
function UnrecognizedPanel({ caseId }: { caseId: string }) {
  const { data } = useQuery({
    queryKey: ['unrecognized', caseId],
    queryFn: () => api<{ items: { field: string; value: string; record: string; first_seen: string; other_cases: number; previous_status: string | null; previous_since: string | null }[] }>('GET', `/cases/${caseId}/unrecognized`),
  })
  if (!data || data.items.length === 0) return null
  return (
    <Section icon={<CircleAlert className="size-4" aria-hidden />} title="The unrecognised value" note="Never guessed at: held until someone finds out what it means" defaultOpen>
      <div className="flex flex-col gap-3">
        {data.items.map((e) => (
          <dl key={`${e.record}|${e.value}`} className="grid grid-cols-4 gap-x-3 gap-y-1 text-sm">
            <dt className="text-muted-foreground">Value</dt><dd className="col-span-3"><code className="rounded bg-muted px-1">{e.value}</code> in {e.field}</dd>
            {e.record && <><dt className="text-muted-foreground">On</dt><dd className="col-span-3"><code className="text-xs">{e.record}</code></dd></>}
            <dt className="text-muted-foreground">First seen</dt><dd className="col-span-3">{exactTime(e.first_seen)}</dd>
            <dt className="text-muted-foreground">Other open cases</dt><dd className="col-span-3">{e.other_cases === 0 ? 'None: only this case' : `${e.other_cases} more with the same word (grouped in the queue)`}</dd>
            <dt className="text-muted-foreground">Previous status</dt>
            <dd className="col-span-3">{e.previous_status ? <>{e.previous_status}{e.previous_since && <span className="text-muted-foreground"> · until {exactTime(e.previous_since)}</span>}</> : <span className="text-muted-foreground">Not known: no earlier status on file</span>}</dd>
          </dl>
        ))}
      </div>
    </Section>
  )
}
