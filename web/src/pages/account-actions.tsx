// Account actions: proposed from a case, approved by a person allowed to, and only then written
// back to the operator's admin. "Applied" means the admin confirmed it, never that we sent it.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, ShieldAlert, UserCheck } from 'lucide-react'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { api, apiAnswer, ApiError, currentUser } from '@/api/client'
import { Choice } from '@/components/choice'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import {
  ACTION_OPTIONS, actionWord, approverWords, CATEGORY_WORDS, FLAG_OPTIONS, WRITE_BACK_TONES, WRITE_BACK_WORDS,
  type AccountActionPage, type AccountActionProposed, type AccountActionSummary, type AccountFinding,
  type WriteBackFailure, type WriteBackHealth,
} from '@/lib/actions'
import { exactTime, statusWord, usd, agoPhrase } from '@/lib/format'
import { Block, Fact, MiniTable } from '@/pages/processor-case'

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'The action failed.'
}

function WriteBackPill({ state }: { state: string | null | undefined }) {
  if (!state) return <span className="text-muted-foreground">Not sent</span>
  return <Pill tone={WRITE_BACK_TONES[state] ?? 'neutral'}>{WRITE_BACK_WORDS[state] ?? state}</Pill>
}

// Shown in the header or the table above, so not repeated in the evidence list.
const EVIDENCE_HIDDEN = new Set(['pending_withdrawals', 'case_id', 'customer_id', 'recommendation_id'])
const EVIDENCE_LABELS: Record<string, string> = {
  status: 'Case status', case_type: 'Case type', opened_at: 'Case opened', reasons: 'Reasons on file',
  sar_reasons: 'SAR reasons', recommendation: 'Recommendation', processor_kind: 'Processor event', amount_cents: 'Amount',
}

// Evidence as a person reads it: reasons by their message, lists one per line, codes in words.
function EvidenceValue({ value }: { value: unknown }) {
  if (value == null || value === '') return <span className="text-muted-foreground">None</span>
  if (Array.isArray(value)) {
    if (value.length === 0) return <span className="text-muted-foreground">None</span>
    return (
      <ul className="flex flex-col gap-0.5">
        {value.map((item, i) => <li key={i}><EvidenceValue value={item} /></li>)}
      </ul>
    )
  }
  if (typeof value === 'object') {
    const o = value as Record<string, unknown>
    if (typeof o.message === 'string') return <>{o.message}</>
    return <>{Object.entries(o).map(([k, v]) => `${statusWord(k)}: ${String(v)}`).join(' · ')}</>
  }
  if (typeof value === 'boolean') return <>{value ? 'Yes' : 'No'}</>
  if (typeof value === 'string' && /^\d{4}-\d{2}-\d{2}T/.test(value)) return <>{exactTime(value)}</>
  return <>{typeof value === 'string' && /^[a-z]+(_[a-z]+)*$/.test(value) ? statusWord(value) : String(value)}</>
}

type Findings = { findings: AccountFinding[]; write_backs: WriteBackHealth; adapter: string; mode: string }

// The list: every open action, then the write-back queue and reconcile findings for ops.
export function AccountActionsPage() {
  const user = currentUser()
  const [state, setState] = useState<'open' | 'closed' | 'all'>('open')
  const list = useQuery({
    queryKey: ['account-actions', state],
    queryFn: () => api<AccountActionSummary[]>('GET', `/account-actions?state=${state}`),
  })
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Account actions</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Restrictions and flags proposed from cases. Nothing reaches the operator's admin until approved.
        </p>
      </div>
      <div className="flex gap-1" role="tablist" aria-label="Which actions">
        {(['open', 'closed', 'all'] as const).map((s) => (
          <button key={s} role="tab" aria-selected={state === s} onClick={() => setState(s)}
            className={state === s ? 'rounded-md bg-brand-soft px-3 py-1.5 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-muted'}>
            {s === 'open' ? 'Open' : s === 'closed' ? 'Closed' : 'All'}
          </button>
        ))}
      </div>
      <Card className="p-0">
        {list.isPending ? <SkeletonRows rows={5} />
          : list.error ? <ErrorState error={list.error} />
            : list.data.length === 0 ? <EmptyState title={state === 'open' ? 'No actions waiting' : 'No actions'}>Propose one from any case with a customer.</EmptyState>
              : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Action</TableHead><TableHead>Customer</TableHead><TableHead>Approval</TableHead>
                      <TableHead>Status</TableHead><TableHead>In the admin</TableHead><TableHead>Proposed</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {list.data.map((a) => (
                      <TableRow key={a.id} className="hover:bg-brand-soft/50">
                        <TableCell><Link to={`/account-actions/${a.id}`} className="font-medium text-link hover:underline">{actionWord(a)}</Link></TableCell>
                        <TableCell>{a.customer_id}</TableCell>
                        <TableCell title={CATEGORY_WORDS[a.category]}>
                          {a.named_approver_required
                            ? <span className="inline-flex items-center gap-1"><UserCheck className="size-3.5" aria-hidden />Named approver</span>
                            : <span className="text-muted-foreground">Any approver</span>}
                        </TableCell>
                        <TableCell><StatusPill status={a.status} /></TableCell>
                        <TableCell><WriteBackPill state={a.write_back_state} /></TableCell>
                        <TableCell>
                          <span title={exactTime(a.proposed_at)}>{agoPhrase(a.proposed_at)}</span>
                          <span className="block text-xs text-muted-foreground">by {a.proposed_by}</span>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
      </Card>
      {user.role === 'ops_admin' && <AdminHealth />}
    </div>
  )
}

function AdminHealth() {
  const { data, error, isPending } = useQuery({ queryKey: ['account-findings'], queryFn: () => api<Findings>('GET', '/account-findings') })
  if (isPending) return <Card><SkeletonRows rows={3} /></Card>
  if (error) return <Card><ErrorState error={error} /></Card>
  const h = data.write_backs
  return (
    <div className="grid grid-cols-3 items-start gap-4">
      <Card className="gap-2 bg-tint p-4 text-sm">
        <h2 className="font-semibold">Write-backs</h2>
        <p className="text-muted-foreground">Adapter: {data.adapter} ({data.mode === 'manual' ? 'a person applies each one' : 'sent by the worker'})</p>
        <dl className="grid grid-cols-2 gap-y-1">
          <dt className="text-muted-foreground">Sending</dt><dd className="font-medium">{h.pending}{h.lag_seconds != null && <span className="text-muted-foreground"> (oldest {Math.round(h.lag_seconds)}s)</span>}</dd>
          <dt className="text-muted-foreground">Waiting for a person</dt><dd className="font-medium">{h.awaiting_person}</dd>
          <dt className="text-muted-foreground">Failed</dt><dd className={h.failed > 0 ? 'font-medium text-danger-ink' : 'font-medium'}>{h.failed}</dd>
          <dt className="text-muted-foreground">Applied</dt><dd className="font-medium">{h.applied}</dd>
        </dl>
      </Card>
      <div className="col-span-2">
        <Block title="Where the admin differs from what we approved" note="Found by the hourly reconcile, in either direction">
          <MiniTable head={['Customer', 'Field', 'We approved', 'Admin has', 'Found']}
            rows={data.findings.map((f) => [f.customer_id, f.field, f.expected, f.actual, exactTime(f.detected_at)])} />
        </Block>
      </div>
    </div>
  )
}

// One action: what it does, the evidence it was proposed on, who may approve, and where the
// change stands in the admin.
export function AccountActionView() {
  const { id = '' } = useParams()
  const { data, error, isPending } = useQuery({ queryKey: ['account-action', id], queryFn: () => api<AccountActionPage>('GET', `/account-actions/${id}`) })
  return (
    <div className="flex flex-col gap-4">
      <Link to="/account-actions" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Account actions
      </Link>
      {isPending ? <Card><SkeletonRows rows={8} /></Card> : error ? <Card><ErrorState error={error} /></Card> : <ActionDetail a={data} />}
    </div>
  )
}

function ActionDetail({ a }: { a: AccountActionPage }) {
  const evidence = a.evidence as Record<string, unknown>
  const pending = Array.isArray(evidence.pending_withdrawals) ? evidence.pending_withdrawals as Record<string, unknown>[] : []
  const wb = a.write_back
  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <div className="flex items-start justify-between gap-6">
          <div>
            <p className="text-sm text-muted-foreground">
              Account action ·{' '}
              <Link to={`/customers/${encodeURIComponent(a.customer_id)}`} className="font-medium text-link hover:underline">{a.customer_id}</Link>
              {a.proposed_from && <> · from <Link to={`/cases/${a.proposed_from}`} className="font-medium text-link hover:underline">case {a.proposed_from.slice(0, 8)}</Link></>}
            </p>
            <h1 className="mt-1 text-3xl font-semibold tracking-tight">{actionWord(a)}</h1>
            <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
              <Fact label="Status"><StatusPill status={a.status} /></Fact>
              <Fact label="In the admin"><WriteBackPill state={a.write_back_state} /></Fact>
              <Fact label="Proposed by">{a.proposed_by}</Fact>
              <Fact label="Owner">{a.assignee_id ?? 'Unclaimed'}</Fact>
            </div>
          </div>
          {a.named_approver_required && <Pill tone="attention"><UserCheck className="size-3" aria-hidden />Named approver required</Pill>}
        </div>
        <p className="mt-4 text-sm"><span className="text-muted-foreground">Why: </span>{a.reason}</p>
        {a.note && <p className="mt-1 text-sm"><span className="text-muted-foreground">Note to add: </span>{a.note}</p>}
      </Card>

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          {a.status === 'approved' && !a.applied && (
            <div className="rounded-xl border border-attention bg-attention-soft p-4 text-sm text-attention-ink" role="status">
              <span className="font-semibold">Approved, not yet applied.</span>{' '}
              {wb?.state === 'awaiting_person' ? 'A person must apply it in the admin and confirm here.'
                : wb?.state === 'failed' || wb?.state === 'customer_closed' ? 'The write-back failed; ops has a case to fix it.'
                  : 'It is applied only once the admin confirms it.'}
            </div>
          )}
          <Block title="Evidence" note="Copied from the case when proposed; an approval is refused if it changed">
            {pending.length > 0 ? (
              <MiniTable head={['Withdrawal', 'Amount', 'Status']} link
                rows={pending.map((w) => [String(w.id), usd(Number(w.amount_cents)), statusWord(String(w.status))])} />
            ) : null}
            <dl className="mt-2 grid grid-cols-4 gap-x-3 gap-y-1 text-sm">
              {Object.entries(evidence).filter(([k]) => !EVIDENCE_HIDDEN.has(k)).map(([k, v]) => (
                <div key={k} className="contents">
                  <dt className="text-muted-foreground">{EVIDENCE_LABELS[k] ?? statusWord(k)}</dt>
                  <dd className="col-span-3 break-words">{k.endsWith('_cents') ? usd(Number(v)) : <EvidenceValue value={v} />}</dd>
                </div>
              ))}
            </dl>
          </Block>
          {wb && (
            <Block title="Write-back" note={`Idempotency key ${wb.idempotency_key.slice(0, 8)}: the admin applies it once, however often it's sent`}>
              <dl className="grid grid-cols-4 gap-x-3 gap-y-1 text-sm">
                <dt className="text-muted-foreground">Mode</dt><dd className="col-span-3">{wb.mode === 'manual' ? 'Manual: a person applies it' : 'Sent by the worker'}</dd>
                <dt className="text-muted-foreground">Attempts</dt><dd className="col-span-3">{wb.attempts}</dd>
                {wb.last_error && <><dt className="text-muted-foreground">Last error</dt><dd className="col-span-3 text-danger-ink">{wb.last_error}</dd></>}
                {wb.applied_at && <><dt className="text-muted-foreground">Applied</dt><dd className="col-span-3">{exactTime(wb.applied_at)}{wb.confirmed_by && ` by ${wb.confirmed_by}`}</dd></>}
                {wb.failed_case_id && <><dt className="text-muted-foreground">Failure case</dt><dd className="col-span-3"><Link to={`/write-back-failures/${wb.failed_case_id}`} className="text-link hover:underline">{wb.failed_case_id.slice(0, 8)}</Link></dd></>}
              </dl>
            </Block>
          )}
          {a.links.length > 0 && (
            <Block title="Linked cases">
              <MiniTable head={['Case', 'Type', 'Why linked', 'Status']} link rows={a.links.map((l) => [l.case_id, statusWord(l.case_type), statusWord(l.reason), statusWord(l.status)])} />
            </Block>
          )}
          <Block title="Case history">
            <ul className="flex flex-col gap-1.5 text-sm">
              {a.audit.map((e, i) => (
                <li key={i} className="flex justify-between gap-4">
                  <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                  <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
        </div>
        <DecidePanel a={a} />
      </div>
    </>
  )
}

function DecidePanel({ a }: { a: AccountActionPage }) {
  const user = currentUser()
  const queryClient = useQueryClient()
  const [note, setNote] = useState('')
  const done = () => { setNote(''); queryClient.invalidateQueries() }
  const claim = useMutation({ mutationFn: () => api('POST', `/account-actions/${a.id}/claim`), onSuccess: done })
  const decide = useMutation({
    mutationFn: (outcome: 'approve' | 'reject') =>
      api('POST', `/account-actions/${a.id}/decision`, { outcome, evidence_hash: a.evidence_hash, note: note.trim() || null }),
    onSuccess: done,
  })
  const confirm = useMutation({ mutationFn: () => api('POST', `/account-actions/${a.id}/confirm`, { note: note.trim() }), onSuccess: done })
  const mine = a.status === 'claimed' && a.assignee_id === user.id
  const hasNote = note.trim() !== ''
  const docsOpen = a.action === 'unrestrict' && a.open_document_cases.length > 0
  const error = claim.error ?? decide.error ?? confirm.error
  return (
    <Card className="sticky top-4 gap-3 p-4">
      <h2 className="text-sm font-semibold">Decision</h2>
      <p className="text-sm text-muted-foreground">
        Approved by {approverWords(a.approver_roles)}, not the person who proposed it.
        {a.named_approver_required && ' Never cleared automatically, at any autonomy level.'}
      </p>
      {a.status === 'proposed' && (a.may_approve
        ? <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim to decide</Button>
        : <p className="rounded-md bg-muted p-3 text-sm text-muted-foreground">{a.why_not || 'You may not approve this action.'}</p>)}
      {a.status === 'claimed' && !mine && <p className="text-sm text-muted-foreground">{a.assignee_id} is deciding this.</p>}
      {mine && (
        <>
          {docsOpen && (
            <p className="flex gap-2 rounded-md bg-attention-soft p-3 text-sm text-attention-ink">
              <ShieldAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
              A document case is open for this customer. Approving needs an override note saying why.
            </p>
          )}
          <label className="text-sm font-medium" htmlFor="action-note">Note</label>
          <Textarea id="action-note" value={note} onChange={(e) => setNote(e.target.value)} placeholder="Why you approve or reject it" rows={3} />
          <div className="flex gap-2">
            <Button className="flex-1 bg-success text-primary-foreground hover:bg-success-ink" disabled={decide.isPending || (docsOpen && !hasNote)} onClick={() => decide.mutate('approve')} aria-describedby="action-why">Approve</Button>
            <Button variant="outline" className="flex-1 border-danger text-danger-ink hover:bg-danger-soft hover:text-danger-ink" disabled={decide.isPending || !hasNote} onClick={() => decide.mutate('reject')} aria-describedby="action-why">Reject</Button>
          </div>
          <p id="action-why" className="text-xs text-muted-foreground">
            {!hasNote ? (docsOpen ? 'Add an override note to enable Approve and Reject.' : 'Add a note to enable Reject.') : 'Approve and Reject are ready.'}
          </p>
        </>
      )}
      {a.write_back?.state === 'awaiting_person' && user.role === 'ops_admin' && (
        <>
          <label className="text-sm font-medium" htmlFor="confirm-note">Applied it in the admin?</label>
          <Textarea id="confirm-note" value={note} onChange={(e) => setNote(e.target.value)} placeholder="Where you applied it" rows={2} />
          <Button disabled={!hasNote || confirm.isPending} onClick={() => confirm.mutate()}>Confirm applied</Button>
        </>
      )}
      {a.decided_by && (
        <p className="text-sm"><span className="text-muted-foreground">Decided by </span>{a.decided_by}{a.decided_at && <span className="text-muted-foreground"> · {exactTime(a.decided_at)}</span>}{a.decision_note && <span className="block text-muted-foreground">“{a.decision_note}”</span>}</p>
      )}
      {error && <p className="text-sm text-danger-ink" role="alert">{problemText(error)}</p>}
    </Card>
  )
}

// A write-back that didn't land: the approval stands; ops sends it again, records it done by
// hand, or dismisses it.
export function WriteBackFailurePage() {
  const { id = '' } = useParams()
  const queryClient = useQueryClient()
  const user = currentUser()
  const [note, setNote] = useState('')
  const [outcome, setOutcome] = useState<string>()
  const { data, error, isPending } = useQuery({ queryKey: ['write-back-failure', id], queryFn: () => api<WriteBackFailure>('GET', `/write-back-failures/${id}`) })
  const done = () => { setNote(''); queryClient.invalidateQueries() }
  const claim = useMutation({ mutationFn: () => api('POST', `/write-back-failures/${id}/claim`), onSuccess: done })
  const resolve = useMutation({ mutationFn: () => api('POST', `/write-back-failures/${id}/resolve`, { outcome, note: note.trim() }), onSuccess: done })
  const words: Record<string, string> = { retry: 'Send it again', applied_by_hand: 'I applied it in the admin', dismissed: 'Dismiss (stays not applied)' }
  return (
    <div className="flex flex-col gap-4">
      <Link to="/account-actions" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Account actions
      </Link>
      {isPending ? <Card><SkeletonRows rows={6} /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <div className="grid grid-cols-3 items-start gap-4">
          <div className="col-span-2 flex flex-col gap-4">
            <Card className="gap-2 p-5">
              <p className="text-sm text-muted-foreground">Write-back failed · {data.case.customer_id}</p>
              <h1 className="text-3xl font-semibold tracking-tight">{data.action ? actionWord(data.action) : 'Account action'} didn't reach the admin</h1>
              {data.why && <p className="text-sm text-danger-ink">{data.why}</p>}
              <p className="text-sm text-muted-foreground">The approval stays recorded; the account is shown as not yet applied until the admin confirms it.</p>
              {data.action_id && <Link to={`/account-actions/${data.action_id}`} className="w-fit text-sm font-medium text-link hover:underline">Open the action</Link>}
            </Card>
            <Block title="Case history">
              <ul className="flex flex-col gap-1.5 text-sm">
                {data.audit.map((e, i) => (
                  <li key={i} className="flex justify-between gap-4">
                    <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                    <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                  </li>
                ))}
              </ul>
            </Block>
          </div>
          <Card className="sticky top-4 gap-3 p-4">
            <h2 className="text-sm font-semibold">Fix it</h2>
            <Fact label="Status"><StatusPill status={data.case.status} /></Fact>
            {data.case.status === 'open' && user.role === 'ops_admin' && <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim</Button>}
            {data.case.status === 'triaging' && data.case.assignee_id === user.id && (
              <>
                <Choice label="What to do" value={outcome} onChange={setOutcome} options={data.outcomes.map((o) => ({ value: o, label: words[o] ?? o }))} />
                <label className="text-sm font-medium" htmlFor="fix-note">Note</label>
                <Textarea id="fix-note" value={note} onChange={(e) => setNote(e.target.value)} rows={3} />
                <Button disabled={!outcome || !note.trim() || resolve.isPending} onClick={() => resolve.mutate()}>Record</Button>
                <p className="text-xs text-muted-foreground">{!outcome ? 'Choose what to do.' : !note.trim() ? 'Add a note to enable Record.' : 'Ready.'}</p>
              </>
            )}
            {(claim.error ?? resolve.error) && <p className="text-sm text-danger-ink" role="alert">{problemText(claim.error ?? resolve.error)}</p>}
          </Card>
        </div>
      )}
    </div>
  )
}

// Propose an action from a case. A refusal (an opposite action is open) says which, and links.
export function ProposeAction({ caseId }: { caseId: string }) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [action, setAction] = useState<string>()
  const [flag, setFlag] = useState<string>()
  const [note, setNote] = useState('')
  const [reason, setReason] = useState('')
  const [refused, setRefused] = useState<AccountActionProposed | null>(null)
  const propose = useMutation({
    mutationFn: () => apiAnswer<AccountActionProposed>(`/cases/${caseId}/account-actions`, {
      action, reason: reason.trim(), flag: action === 'add_flag' ? flag : null, note: action === 'add_note' ? note.trim() : null,
    }, [409]),
    onSuccess: (result) => {
      queryClient.invalidateQueries()
      if (result.outcome === 'refused') { setRefused(result); return }
      setOpen(false)
      if (result.action_id) navigate(`/account-actions/${result.action_id}`)
    },
  })
  const ready = action && reason.trim() && (action !== 'add_flag' || flag) && (action !== 'add_note' || note.trim())
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => { setOpen(true); setRefused(null) }}>Propose account action</Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Propose an account action</DialogTitle>
            <DialogDescription>This case's evidence is copied with it. Someone else who is allowed to approve it must do so before anything reaches the admin.</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-2">
            <span className="text-sm font-medium">Action</span>
            <Choice label="Action" value={action} onChange={setAction} options={ACTION_OPTIONS} />
            {action === 'add_flag' && <><span className="text-sm font-medium">Flag</span><Choice label="Flag" value={flag} onChange={setFlag} options={FLAG_OPTIONS} /></>}
            {action === 'add_note' && (
              <label className="flex flex-col gap-1 text-sm font-medium">Note to add in the admin
                <Textarea value={note} onChange={(e) => setNote(e.target.value)} rows={2} />
              </label>
            )}
            <label className="flex flex-col gap-1 text-sm font-medium">Why, for the approver
              <Textarea value={reason} onChange={(e) => setReason(e.target.value)} rows={3} placeholder="What you saw on this case" />
            </label>
            <p className="text-xs text-muted-foreground">{ready ? 'Ready to propose.' : 'Choose an action and say why to enable Propose.'}</p>
          </div>
          {refused && (
            <p className="rounded-md bg-attention-soft p-3 text-sm text-attention-ink" role="alert">
              {refused.message}{' '}
              {refused.conflicts_with && <Link to={`/account-actions/${refused.conflicts_with}`} className="font-medium underline">Open it</Link>}
            </p>
          )}
          {propose.error && <p className="text-sm text-danger-ink" role="alert">{problemText(propose.error)}</p>}
          <DialogFooter>
            <Button variant="outline" onClick={() => setOpen(false)}>Cancel</Button>
            <Button disabled={!ready || propose.isPending} onClick={() => propose.mutate()}>Propose</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
