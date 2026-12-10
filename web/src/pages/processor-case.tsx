import { useMutation, useQueryClient } from '@tanstack/react-query'
import { ProposeAction } from '@/pages/account-actions'
import { canRequestDocuments, RequestDocuments } from '@/pages/documents'
import { canPropose } from '@/pages/case-detail'
import { AlertTriangle, FileSearch, Link2, Sparkles } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import { api, ApiError, currentUser, type CaseDetail, type ProcessorCaseDetail, type StatusDraft } from '@/api/client'
import { Choice } from '@/components/choice'
import { Pill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { caseTypeWord, exactTime, statusWord, usd } from '@/lib/format'

// What each processor case kind is, in a reviewer's words.
const KIND_WORDS: Record<string, string> = {
  chargeback: 'Chargeback', decline: 'Declined or returned payment', unmatched: 'Report row that matched nothing',
  status_unknown: 'Status word nobody has mapped', missing_event: 'Missing processor event', outage: 'Processor gone quiet',
  discrepancy: 'Report disagrees with webhooks', tracker_only: 'In your tracker, not in the report',
  charged_back_after_payout: 'Charged back after the payout', unreadable_row: 'Unreadable report row',
}

const MEANINGS: Record<string, string> = {
  deposit_pending: 'Deposit pending', deposit_settled: 'Deposit settled', deposit_declined: 'Deposit declined',
  deposit_returned: 'Deposit returned', deposit_charged_back: 'Deposit charged back', chargeback_reversed: 'Chargeback reversed',
  payout_received: 'Payout received', payout_paid: 'Payout paid', payout_failed: 'Payout failed',
}
export const meaningWord = (m: string | null | undefined) => (m ? MEANINGS[m] ?? m : 'Not mapped')

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'The action failed.'
}

export function ProcessorCase({ detail, p }: { detail: CaseDetail; p: ProcessorCaseDetail }) {
  const s = p.subject
  const details = (s.details ?? {}) as Record<string, unknown>
  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <div className="flex items-start justify-between gap-6">
          <div>
            <p className="text-sm text-muted-foreground">
              {caseTypeWord(detail.case.case_type)} · {s.adapter.replaceAll('_', ' ')} · {s.item_ref}
              {detail.case.customer_id && (
                <> · <Link to={`/customers/${encodeURIComponent(detail.case.customer_id)}`} className="font-medium text-link hover:underline">{detail.case.customer_id}</Link></>
              )}
            </p>
            <h1 className="mt-1 text-3xl font-semibold tracking-tight">{KIND_WORDS[s.kind] ?? s.kind}</h1>
            <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
              <Fact label="Status"><StatusPill status={detail.case.status} /></Fact>
              {s.amount_cents != null && <Fact label="Amount">{usd(s.amount_cents)}{s.deposit_amount_cents != null && s.amount_cents < s.deposit_amount_cents && <span className="text-muted-foreground"> of {usd(s.deposit_amount_cents)} (partial)</span>}</Fact>}
              {s.deposit_id && <Fact label="Deposit">{s.deposit_id}</Fact>}
              {s.raw_status && <Fact label="Processor said">“{s.raw_status}”</Fact>}
              {s.processor_reason_code && <Fact label="Reason code">{s.processor_reason_code}</Fact>}
              {s.matched_by && <Fact label="Matched by">{s.matched_by.replaceAll('_', ' ')}</Fact>}
              <Fact label="Owner">{detail.case.assignee_id ?? 'Unclaimed'}</Fact>
            </div>
          </div>
          <div className="flex flex-col items-end gap-2">
            {s.urgent && <Pill tone="danger"><AlertTriangle className="size-3" aria-hidden />Urgent: risk lead</Pill>}
            {detail.case.customer_id && canPropose() && <ProposeAction caseId={detail.case.id} />}
            {detail.case.customer_id && canRequestDocuments() && <RequestDocuments caseId={detail.case.id} />}
          </div>
        </div>
        {typeof details.why === 'string' && <p className="mt-4 text-sm text-muted-foreground">{details.why}</p>}
        {typeof details.message === 'string' && <p className="mt-4 text-sm text-danger-ink">{details.message}</p>}
      </Card>

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          {p.evidence && <EvidencePanel detail={detail} p={p} />}
          {Array.isArray(details.candidates) && details.candidates.length > 0 && (
            <Block title="Possible deposits" note="Same amount, within a day. Listed for you to check; never linked automatically.">
              <MiniTable head={['Deposit', 'Customer', 'Amount', 'Made']} rows={(details.candidates as Record<string, string | number>[]).map((c) => [String(c.deposit_id), String(c.customer_id), usd(Number(c.amount_cents)), exactTime(String(c.created_at))])} />
            </Block>
          )}
          {p.links.length > 0 && (
            <Block icon={<Link2 className="size-4" aria-hidden />} title={`${p.links.length} linked case${p.links.length === 1 ? '' : 's'}`} note={p.links.some((l) => l.reason === 'blocked_by_status') ? 'Withdrawals this word blocks; publishing a mapping re-checks every one' : undefined}>
              <MiniTable head={['Case', 'Type', 'Customer', 'Status', 'Why']} rows={p.links.map((l) => [l.case_id, caseTypeWord(l.case_type), l.customer_id ?? '—', statusWord(l.status), l.reason.replaceAll('_', ' ')])} link />
            </Block>
          )}
          {p.facts.length > 0 && (
            <Block title="What the processor said" note="Every fact on file, in order. Refused ones stay on the record.">
              <MiniTable head={['Word', 'Means', 'Outcome', 'Amount', 'When']} rows={p.facts.map((f) => [`#${f.id} “${f.raw_status}”`, meaningWord(f.meaning), statusWord(f.outcome), usd(f.amount_cents), exactTime(f.occurred_at)])} />
            </Block>
          )}
          <Block title="Case history">
            <ul className="flex flex-col gap-1.5 text-sm">
              {p.audit.map((e, i) => (
                <li key={i} className="flex justify-between gap-4">
                  <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                  <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
        </div>
        <ResolvePanel detail={detail} p={p} />
      </div>
    </>
  )
}

export function Fact({ label, children }: { label: string; children: ReactNode }) {
  return <div className="flex items-center gap-2"><span className="text-muted-foreground">{label}</span><span className="font-medium">{children}</span></div>
}

export function Block({ title, note, icon, children }: { title: string; note?: string; icon?: ReactNode; children: ReactNode }) {
  return (
    <section className="rounded-xl border bg-card" aria-label={title}>
      <div className="flex items-center gap-2 border-b px-4 py-3">
        {icon}<h2 className="text-sm font-semibold">{title}</h2>
        {note && <span className="truncate text-xs text-muted-foreground">{note}</span>}
      </div>
      <div className="px-4 py-3">{children}</div>
    </section>
  )
}

export function MiniTable({ head, rows, link }: { head: string[]; rows: string[][]; link?: boolean }) {
  if (rows.length === 0) return <p className="text-sm text-muted-foreground">None.</p>
  return (
    <div className="max-h-96 overflow-auto" tabIndex={0} role="region" aria-label={head.join(', ')}>
      <table className="w-full text-sm">
        <thead><tr>{head.map((h) => <th key={h} className="pb-2 text-left text-xs font-medium text-muted-foreground">{h}</th>)}</tr></thead>
        <tbody>
          {rows.map((row, r) => (
            <tr key={r} className="border-t">
              {row.map((cell, i) => (
                <td key={i} className="py-1.5 pr-3">
                  {link && i === 0 ? <Link to={`/cases/${cell}`} className="font-medium text-link hover:underline">{cell.slice(0, 8)}</Link> : cell}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

// The evidence for an unknown word: every number from a query, no model. Publishing a mapping
// is the only way the block lifts, and it re-checks every linked withdrawal.
function EvidencePanel({ detail, p }: { detail: CaseDetail; p: ProcessorCaseDetail }) {
  const e = p.evidence!
  const user = currentUser()
  return (
    <>
      <Block icon={<FileSearch className="size-4" aria-hidden />} title="Evidence" note="Counted from the facts on file. No AI involved.">
        <dl className="grid grid-cols-3 gap-4 text-sm">
          <Stat label="First seen">{e.first_seen ? exactTime(e.first_seen) : '—'}</Stat>
          <Stat label="Last seen">{e.last_seen ? exactTime(e.last_seen) : '—'}</Stat>
          <Stat label="Open withdrawals blocked">{e.open_withdrawals_blocked}</Stat>
          <Stat label="Deposits carrying it">{e.deposits}</Stat>
          <Stat label="Customers">{e.customers}</Stat>
          <Stat label="Deposit value">{usd(e.amount_cents)}</Stat>
          {e.payout_events > 0 && <Stat label="Payout callbacks">{e.payout_events}</Stat>}
        </dl>
        {e.rows.length > 0 && (
          <div className="mt-4">
            <MiniTable head={['Deposit', 'Customer', 'Amount', 'Before this word', 'Since']} rows={e.rows.map((r) => [r.deposit_id, r.customer_id ?? '—', usd(r.amount_cents), r.previous_state ? meaningWord(r.previous_state) : `Nothing reported (yours: ${statusWord(r.operator_status).toLowerCase()})`, r.previous_since ? exactTime(r.previous_since) : '—'])} />
          </div>
        )}
        <div className="mt-4 flex flex-col gap-2 border-t pt-3">
          <p className="text-xs text-muted-foreground">Words {e.adapter.replaceAll('_', ' ')} already uses (status map v{e.status_map_version})</p>
          {Object.entries(e.recognized).map(([kind, list]) => (
            <div key={kind} className="flex flex-wrap items-center gap-1.5 text-xs">
              <span className="w-16 text-muted-foreground">{kind === 'deposit' ? 'Deposits' : 'Payouts'}</span>
              {(list ?? []).map((m) => <Pill key={m.word} tone="neutral" outline><span className="font-mono">{m.word}</span> → {meaningWord(m.meaning)}</Pill>)}
            </div>
          ))}
        </div>
      </Block>
      <DraftSummary caseId={detail.case.id} />
      {user.role === 'ops_admin' && detail.case.status === 'open' && <PublishMapping p={p} />}
    </>
  )
}

function Stat({ label, children }: { label: string; children: ReactNode }) {
  return <div><dt className="text-xs text-muted-foreground">{label}</dt><dd className="font-medium">{children}</dd></div>
}

function DraftSummary({ caseId }: { caseId: string }) {
  const draft = useMutation({ mutationFn: () => api<{ draft: StatusDraft | null; notice: string | null }>('POST', `/cases/${caseId}/status-summary`) })
  return (
    <Block icon={<Sparkles className="size-4" aria-hidden />} title="AI draft" note="Advice only: it never maps a word or lifts a block">
      {!draft.data ? (
        <Button variant="outline" size="sm" onClick={() => draft.mutate()} disabled={draft.isPending}>{draft.isPending ? 'Drafting…' : 'Draft a summary'}</Button>
      ) : draft.data.draft ? (
        <div className="flex flex-col gap-2 text-sm">
          {draft.data.draft.summary && <p>{draft.data.draft.summary}</p>}
          <ul className="flex flex-col gap-1">
            {(draft.data.draft.claims ?? []).map((c, i) => <li key={i}>{c.text} <span className="text-xs text-muted-foreground">[{c.record}]</span></li>)}
          </ul>
          {draft.data.draft.suggested_mapping && (
            <p className="rounded-md bg-muted p-2">Suggests: <span className="font-medium">{meaningWord(draft.data.draft.suggested_mapping.meaning)}</span> — {draft.data.draft.suggested_mapping.why}</p>
          )}
          {draft.data.draft.claims_dropped > 0 && <p className="text-xs text-muted-foreground">{draft.data.draft.claims_dropped} claim(s) cited nothing on file and were removed.</p>}
        </div>
      ) : <p className="text-sm text-muted-foreground">{draft.data.notice}</p>}
      {draft.error && <p className="text-sm text-danger-ink" role="alert">{problemText(draft.error)}</p>}
    </Block>
  )
}

function PublishMapping({ p }: { p: ProcessorCaseDetail }) {
  const e = p.evidence!
  const queryClient = useQueryClient()
  const kind = e.payout_events > 0 && e.deposits === 0 ? 'payout' : 'deposit'
  const [meaning, setMeaning] = useState('')
  const [note, setNote] = useState('')
  const options = (kind === 'payout'
    ? ['payout_received', 'payout_paid', 'payout_failed']
    : ['deposit_pending', 'deposit_settled', 'deposit_declined', 'deposit_returned', 'deposit_charged_back', 'chargeback_reversed'])
    .map((value) => ({ value, label: meaningWord(value) }))
  const publish = useMutation({
    mutationFn: () => api<{ facts_reapplied: number; withdrawals_rechecked: number }>('POST', `/processors/${e.adapter}/status-maps`, {
      based_on_version: e.status_map_version, note, add: { [kind]: { [e.word]: meaning } },
    }),
    onSuccess: () => queryClient.invalidateQueries(),
  })
  return (
    <Block title="Say what it means" note="Published as a new status-map version, with your note">
      <div className="flex flex-col gap-3 text-sm">
        <p className="text-muted-foreground">“{e.word}” from {e.adapter.replaceAll('_', ' ')} means:</p>
        <Choice label="Meaning" value={meaning} options={options} onChange={setMeaning} className="w-80" />
        <Textarea value={note} onChange={(x) => setNote(x.target.value)} rows={2} placeholder="How you know (the processor's docs, a support ticket…)" aria-label="Note" />
        <Button onClick={() => publish.mutate()} disabled={publish.isPending || !meaning || !note.trim()} className="w-fit">
          Publish and re-check {e.open_withdrawals_blocked} withdrawal{e.open_withdrawals_blocked === 1 ? '' : 's'}
        </Button>
        {publish.data && <p className="text-success-ink">Re-applied {publish.data.facts_reapplied} facts; re-checked {publish.data.withdrawals_rechecked} withdrawals.</p>}
        {publish.error && <p className="text-danger-ink" role="alert">{problemText(publish.error)}</p>}
      </div>
    </Block>
  )
}

const OUTCOME_WORDS: Record<string, string> = { resolved: 'Resolved', written_off: 'Written off', matched: 'Matched to a deposit', dismissed: 'Dismissed' }

function ResolvePanel({ detail, p }: { detail: CaseDetail; p: ProcessorCaseDetail }) {
  const user = currentUser()
  const queryClient = useQueryClient()
  const [outcome, setOutcome] = useState('')
  const [reason, setReason] = useState('')
  const [recovered, setRecovered] = useState('')
  const [deposit, setDeposit] = useState('')
  const [note, setNote] = useState('')
  const dispute = p.subject.kind === 'chargeback' || p.subject.kind === 'decline'
  const action = useMutation({
    mutationFn: ({ path, body }: { path: string; body?: unknown }) => api('POST', path, body),
    onSuccess: () => queryClient.invalidateQueries(),
  })
  const status = detail.case.status
  const mine = detail.case.assignee_id === user.id
  const claimable = user.role === 'reviewer' && !detail.case.assignee_id && (status === 'declined' || status === 'open') && p.outcomes.length > 0
  const resolving = mine && status === 'under_review'
  const dollars = Number(recovered)
  const resolve = () => action.mutate({
    path: `/cases/${detail.case.id}/resolve`,
    body: {
      outcome, note,
      ...(dispute ? { reason_code: reason, amount_recovered_cents: Math.round(dollars * 100) } : {}),
      ...(outcome === 'matched' ? { deposit_id: deposit } : {}),
    },
  })
  return (
    <Card className="sticky top-6 gap-4 p-5 shadow-sm">
      <h2 className="text-sm font-semibold">Resolution</h2>
      {p.resolution ? (
        <div className="flex flex-col gap-2 text-sm">
          <StatusPill status={p.resolution.outcome} />
          <p>By {p.resolution.resolved_by}, {exactTime(p.resolution.resolved_at)}.</p>
          {p.resolution.reason_code && <p>Reason code <span className="font-medium">{p.resolution.reason_code}</span></p>}
          {p.resolution.amount_recovered_cents != null && <p>Recovered <span className="font-medium">{usd(p.resolution.amount_recovered_cents)}</span></p>}
          <p className="rounded-md bg-muted p-3 text-muted-foreground">“{p.resolution.note}”</p>
        </div>
      ) : p.subject.kind === 'status_unknown' ? (
        <p className="text-sm text-muted-foreground">Closes only when ops publishes what the word means. That re-checks every linked withdrawal; nothing lifts the block before then.</p>
      ) : status === 'reversed_by_processor' || status === 'auto_resolved' ? (
        <p className="text-sm text-muted-foreground">{status === 'reversed_by_processor' ? 'The processor reversed it. The customer’s withdrawals were re-checked.' : 'Closed by the event it was waiting for.'}</p>
      ) : claimable ? (
        <>
          <p className="text-sm text-muted-foreground">Claim it to work it. Only its owner resolves it.</p>
          <Button onClick={() => action.mutate({ path: `/cases/${detail.case.id}/claim` })} disabled={action.isPending}>Claim case</Button>
        </>
      ) : resolving ? (
        <div className="flex flex-col gap-3 text-sm">
          <Choice label="Outcome" value={outcome} onChange={setOutcome} options={p.outcomes.map((o) => ({ value: o, label: OUTCOME_WORDS[o] ?? o }))} placeholder="Choose an outcome…" />
          {dispute && (
            <>
              <label className="flex flex-col gap-1"><span className="font-medium">Reason code</span><Input value={reason} onChange={(x) => setReason(x.target.value)} placeholder="e.g. won_representment" /></label>
              <label className="flex flex-col gap-1"><span className="font-medium">Recovered (dollars)</span><Input inputMode="decimal" value={recovered} onChange={(x) => setRecovered(x.target.value)} placeholder="0.00" /></label>
            </>
          )}
          {outcome === 'matched' && (
            <label className="flex flex-col gap-1"><span className="font-medium">Deposit ID</span><Input value={deposit} onChange={(x) => setDeposit(x.target.value)} /></label>
          )}
          <label className="flex flex-col gap-1"><span className="font-medium">Note</span><Textarea value={note} onChange={(x) => setNote(x.target.value)} rows={3} placeholder="What you did and why" /></label>
          <Button onClick={resolve} disabled={action.isPending || !outcome || !note.trim() || (dispute && (!reason.trim() || recovered === '' || Number.isNaN(dollars)))}>
            Resolve
          </Button>
        </div>
      ) : (
        <p className="text-sm text-muted-foreground">{detail.case.assignee_id ? `With ${detail.case.assignee_id}.` : 'Your role can view this case.'}</p>
      )}
      {action.error && <p className="rounded-md bg-danger-soft p-3 text-sm text-danger-ink" role="alert">{problemText(action.error)}</p>}
    </Card>
  )
}
