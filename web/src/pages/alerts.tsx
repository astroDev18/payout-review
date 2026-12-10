// Alerts: the triage queue, an alert case, the intake page for ops, and the severity policy.
// Every alert is a case with an owner, a severity and an outcome; none is dropped.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, ArrowLeft, Clock, MessageSquare } from 'lucide-react'
import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { api, ApiError, currentUser, type CaseDetail } from '@/api/client'
import type { components } from '@/api/schema'
import { Choice } from '@/components/choice'
import { ProcedureLines } from '@/components/procedure'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import { ago, exactTime, plural } from '@/lib/format'
import { cn } from '@/lib/utils'
import { ProposeAction } from '@/pages/account-actions'
import { canRequestDocuments, RequestDocuments } from '@/pages/documents'
import { Block, Fact, MiniTable } from '@/pages/processor-case'
import { AgentPanel } from '@/components/agent-panel'

type AlertQueue = components['schemas']['AlertQueue']
type AlertItem = components['schemas']['AlertItem']
type AlertDetail = components['schemas']['AlertDetail']
type AlertIntake = components['schemas']['AlertIntake']
type AlertPolicies = components['schemas']['AlertPolicies']
type Severity = AlertItem['severity']

const SEVERITIES: Severity[] = ['critical', 'high', 'medium', 'low']
const SEVERITY_WORDS: Record<Severity, string> = { critical: 'Critical', high: 'High', medium: 'Medium', low: 'Low' }
const SEVERITY_TONES = { critical: 'danger', high: 'attention', medium: 'neutral', low: 'neutral' } as const

export function SeverityPill({ severity }: { severity: Severity }) {
  return <Pill tone={SEVERITY_TONES[severity]} outline={severity === 'low'}>{SEVERITY_WORDS[severity]}</Pill>
}

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'The action failed.'
}

const slaWords = (minutes: number) => (minutes % 60 === 0 ? plural(minutes / 60, 'hour') : plural(minutes, 'minute'))

// A kind the policy doesn't know reads as sent ("Chip dumping"), beside an "unrecognised" tag.
function kindTitle(i: AlertItem) {
  if (i.recognised || !i.parsed) return i.recognised ? i.kind_title : 'Unparsed Slack message'
  const words = i.kind.replaceAll('_', ' ')
  return words.charAt(0).toUpperCase() + words.slice(1)
}

// A duration ahead, in the largest whole unit: "45m", "3h", "2d".
function untilWords(ms: number) {
  const minutes = Math.max(1, Math.round(ms / 60_000))
  return minutes < 60 ? `${minutes}m` : minutes < 48 * 60 ? `${Math.round(minutes / 60)}h` : `${Math.round(minutes / 1440)}d`
}

// Due in words. Overdue reads amber; a wait past a day reads red, as on the withdrawal queue.
function Due({ item }: { item: AlertItem }) {
  if (item.status !== 'open' && item.status !== 'triaging') return <span className="text-muted-foreground">Closed</span>
  const late = Date.now() - new Date(item.due_at).getTime()
  if (!item.overdue) return <span className="text-muted-foreground" title={exactTime(item.due_at)}>Due in {untilWords(-late)}</span>
  return (
    <span className={cn('inline-flex items-center gap-1 font-medium', late > 24 * 3600_000 ? 'text-danger-ink' : 'text-attention-ink')} title={exactTime(item.due_at)}>
      <Clock className="size-3.5" aria-hidden />Past SLA by {ago(item.due_at)}
    </span>
  )
}

export function AlertsPage() {
  const [state, setState] = useState<'open' | 'closed' | 'all'>('open')
  const { data, error, isPending } = useQuery({ queryKey: ['alerts', state], queryFn: () => api<AlertQueue>('GET', `/alerts?state=${state}`) })
  const counts = useMemo(() => {
    const out: Record<string, number> = {}
    for (const i of data?.items ?? []) out[i.severity] = (out[i.severity] ?? 0) + 1
    return out
  }, [data])
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Alerts</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Most severe first. An open alert holds the customer's withdrawals until it's closed.
        </p>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex gap-1" role="tablist" aria-label="Which alerts">
          {(['open', 'closed', 'all'] as const).map((s) => (
            <button key={s} role="tab" aria-selected={state === s} onClick={() => setState(s)}
              className={state === s ? 'rounded-md bg-brand-soft px-3 py-1.5 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-muted'}>
              {s === 'open' ? 'Open' : s === 'closed' ? 'Closed' : 'All'}
            </button>
          ))}
        </div>
        {data && state === 'open' && (
          <p className="text-sm text-muted-foreground">
            {SEVERITIES.map((s) => `${counts[s] ?? 0} ${s}`).join(' · ')} · SLAs {SEVERITIES.map((s) => slaWords(data.policy.sla_minutes[s] ?? 0)).join(' / ')}
          </p>
        )}
      </div>
      <Card className="p-0">
        {isPending ? <SkeletonRows rows={6} />
          : error ? <ErrorState error={error} />
            : data.items.length === 0 ? <EmptyState title={state === 'open' ? 'No open alerts' : 'No alerts'}>Alerts arrive by webhook or from Slack.</EmptyState>
              : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Severity</TableHead><TableHead>Alert</TableHead><TableHead>Customer</TableHead>
                      <TableHead className="text-right">Seen</TableHead><TableHead>SLA</TableHead><TableHead>Owner</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {data.items.map((i, n) => {
                      // A customer's facts show on their first row only; the rows after it are the
                      // same person, so repeating the chips would only add noise.
                      const sameCustomer = n > 0 && i.customer_id != null && data.items[n - 1].customer_id === i.customer_id
                      return (
                      <TableRow key={i.id} className="hover:bg-brand-soft/50">
                        <TableCell><SeverityPill severity={i.severity} /></TableCell>
                        <TableCell className="max-w-md">
                          <Link to={`/alerts/${i.id}`} className="font-medium text-link hover:underline">{kindTitle(i)}</Link>
                          {!i.recognised && i.parsed && <span className="ml-2 text-xs text-attention-ink">unrecognised kind</span>}
                          <p className="truncate text-xs text-muted-foreground">{i.title}</p>
                        </TableCell>
                        <TableCell>
                          {sameCustomer ? <span className="text-muted-foreground">{i.customer_id}</span> : i.customer_id ?? <span className="text-muted-foreground" title="Not on file yet: linked when they are ingested">{i.customer_ref ?? 'No customer given'} · not on file yet</span>}
                          {!sameCustomer && <FactChips facts={i.facts} />}
                        </TableCell>
                        <TableCell className="text-right tabular-nums">{i.count > 1 ? `${i.count}×` : '1'}</TableCell>
                        <TableCell><Due item={i} /></TableCell>
                        <TableCell className="text-muted-foreground">{i.assignee_id ?? 'Unclaimed'}</TableCell>
                      </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              )}
      </Card>
    </div>
  )
}

// One alert case: what came in, the computed facts, the procedure, and the outcome.
export function AlertCase({ detail, a }: { detail: CaseDetail; a: AlertDetail }) {
  const i = a.item
  const e = a.enrichment
  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <div className="flex items-start justify-between gap-6">
          <div>
            <p className="text-sm text-muted-foreground">
              Alert · {i.source}
              {i.customer_id
                ? <> · <Link to={`/customers/${encodeURIComponent(i.customer_id)}`} className="font-medium text-link hover:underline">{i.customer_id}</Link></>
                : i.customer_ref && <> · {i.customer_ref} (not on file yet)</>}
            </p>
            <h1 className="mt-1 text-3xl font-semibold tracking-tight">{kindTitle(i)}</h1>
            <p className="mt-1 text-sm">{i.title}</p>
            <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
              <Fact label="Status"><StatusPill status={i.status} /></Fact>
              <Fact label="Severity"><SeverityPill severity={i.severity} /></Fact>
              <Fact label="Seen">{plural(i.count, 'time')}</Fact>
              <Fact label="SLA"><Due item={i} /></Fact>
              <Fact label="Owner">{i.assignee_id ?? 'Unclaimed'}</Fact>
            </div>
          </div>
          <div className="flex flex-col items-end gap-2">
            {!i.recognised && <Pill tone="attention"><AlertTriangle className="size-3" aria-hidden />{i.parsed ? 'Unrecognised kind' : 'Unparsed Slack message'}</Pill>}
            {i.opening > 1 && <Pill tone="neutral">Reopened ({plural(i.opening - 1, 'time')})</Pill>}
            {detail.case.customer_id && ['reviewer', 'ops_admin', 'finance_compliance'].includes(currentUser().role) && <ProposeAction caseId={detail.case.id} />}
            {detail.case.customer_id && canRequestDocuments() && <RequestDocuments caseId={detail.case.id} />}
          </div>
        </div>
      </Card>

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          <Block title="What we know about the customer" note="From what's on file; missing data is never a no">
            <dl className="grid grid-cols-3 gap-4 text-sm">
              <EnrichmentFact label="Accounts at this address"
                value={e.shared_address.state === 'computed' ? String(e.shared_address.accounts) : null}
                detail={e.shared_address.state === 'computed' ? (e.shared_address.customer_ids.length > 1 ? e.shared_address.customer_ids.join(', ') : 'Only this account') : e.shared_address.missing} />
              <EnrichmentFact label="Multiple accounts"
                value={e.multiple_accounts.answer === 'not_available' ? null : e.multiple_accounts.answer === 'yes' ? 'Yes' : 'No'}
                tone={e.multiple_accounts.answer === 'yes' ? 'attention' : undefined}
                detail={e.multiple_accounts.answer === 'yes'
                  ? `Via ${e.multiple_accounts.via.join(', ').replaceAll('_', ' ')}: ${e.multiple_accounts.linked_customer_ids.join(', ')}`
                  : e.multiple_accounts.missing.length ? `Missing: ${e.multiple_accounts.missing.join(', ').replaceAll('_', ' ')}` : 'Address, device and payment method all on file; none shared'} />
              <EnrichmentFact label="Name on payment method"
                value={e.name_on_payment.answer === 'not_available' ? null : e.name_on_payment.answer === 'match' ? 'Matches' : 'Differs'}
                tone={e.name_on_payment.answer === 'mismatch' ? 'attention' : undefined}
                detail={e.name_on_payment.answer === 'not_available' ? e.name_on_payment.missing
                  : e.name_on_payment.methods.map((m) => `${m.holder_name || 'blank'}${m.matches === false ? ' (differs)' : ''}`).join(', ') + ` vs ${e.name_on_payment.account_name}`} />
            </dl>
          </Block>
          <Block title={a.procedure ? `Procedure v${a.procedure.version}` : 'Procedure'} note={a.procedure ? undefined : 'None written for this kind yet; ops can add one in Procedures.'}>
            {a.procedure ? <ProcedureLines procedure={a.procedure} /> : <p className="text-sm text-muted-foreground">Use your judgment and say what you did in the note.</p>}
          </Block>
          <Block title="What the source sent" note="Every occurrence, edit and deletion, kept as sent">
            <MiniTable head={['Event', 'Source ID', 'Happened', 'Received']} rows={a.events.map((ev) => [ev.event, ev.source_id, exactTime(ev.occurred_at), exactTime(ev.received_at)])} />
          </Block>
          {a.slack_replies.length > 0 && (
            <Block title="Reply to the Slack thread" icon={<MessageSquare className="size-4" aria-hidden />}>
              <ul className="flex flex-col gap-2 text-sm">
                {a.slack_replies.map((p, n) => (
                  <li key={n}>
                    <p>{p.text}</p>
                    <p className="text-xs text-muted-foreground">
                      {p.sent_at ? `Posted ${exactTime(p.sent_at)}` : `Not posted yet: ${plural(p.attempts, 'attempt')}${p.last_error ? `, last error “${p.last_error}”` : ''}; next try ${exactTime(p.next_attempt_at)}`}
                    </p>
                  </li>
                ))}
              </ul>
            </Block>
          )}
          <AgentPanel caseId={detail.case.id} />
          <Block title="Case history">
            <ul className="flex flex-col gap-1.5 text-sm">
              {a.audit.map((ev, n) => (
                <li key={n} className="flex justify-between gap-4">
                  <span>{ev.action.replaceAll('_', ' ').replace(/^./, (c) => c.toUpperCase())} <span className="text-muted-foreground">by {ev.actor_id}</span></span>
                  <span className="text-muted-foreground">{exactTime(ev.occurred_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
        </div>
        <ResolvePanel detail={detail} a={a} />
      </div>
    </>
  )
}

function EnrichmentFact({ label, value, detail, tone }: { label: string; value: string | null; detail?: string | null; tone?: 'attention' }) {
  return (
    <div className="flex flex-col gap-1 rounded-lg bg-tint p-3">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className={cn('text-lg font-semibold', value === null && 'text-muted-foreground', tone === 'attention' && 'text-attention-ink')}>{value ?? 'Not available'}</dd>
      {detail && <dd className="text-xs text-muted-foreground">{detail}</dd>}
    </div>
  )
}

function ResolvePanel({ detail, a }: { detail: CaseDetail; a: AlertDetail }) {
  const user = currentUser()
  const queryClient = useQueryClient()
  const [outcome, setOutcome] = useState<string>()
  const [code, setCode] = useState('')
  const [note, setNote] = useState('')
  const done = () => { setNote(''); setCode(''); queryClient.invalidateQueries() }
  const claim = useMutation({ mutationFn: () => api('POST', `/cases/${detail.case.id}/claim`), onSuccess: done })
  const resolve = useMutation({
    mutationFn: () => api('POST', `/cases/${detail.case.id}/resolve`, { outcome, note: note.trim(), reason_code: code.trim() || null }),
    onSuccess: done,
  })
  const status = a.item.status
  const mine = status === 'triaging' && a.item.assignee_id === user.id
  const words: Record<string, string> = { actioned: 'Actioned: something was done', dismissed: 'Dismissed: nothing to do' }
  return (
    <Card className="sticky top-4 gap-3 p-4">
      <h2 className="text-sm font-semibold">Outcome</h2>
      {status === 'open' && (user.role === 'reviewer'
        ? <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim to triage</Button>
        : <p className="text-sm text-muted-foreground">A reviewer claims and closes alerts.</p>)}
      {status === 'triaging' && !mine && <p className="text-sm text-muted-foreground">{a.item.assignee_id} is triaging this.</p>}
      {mine && (
        <>
          <Choice label="Outcome" value={outcome} onChange={setOutcome} options={a.outcomes.map((o) => ({ value: o, label: words[o] ?? o }))} />
          <label className="flex flex-col gap-1 text-sm font-medium">Your label <span className="text-xs font-normal text-muted-foreground">Optional, e.g. docs_requested</span>
            <Input value={code} onChange={(ev) => setCode(ev.target.value)} maxLength={64} />
          </label>
          <label className="flex flex-col gap-1 text-sm font-medium">Note
            <Textarea value={note} onChange={(ev) => setNote(ev.target.value)} rows={3} placeholder="What you checked and did" />
          </label>
          <Button disabled={!outcome || !note.trim() || resolve.isPending} onClick={() => resolve.mutate()}>Close the alert</Button>
          <p className="text-xs text-muted-foreground">{!outcome ? 'Choose an outcome.' : !note.trim() ? 'Add a note to enable Close.' : 'Ready.'} Closing re-checks the customer's withdrawals{a.slack_replies.length || a.item.source.startsWith('slack:') ? ' and replies in the Slack thread' : ''}.</p>
        </>
      )}
      {(status === 'actioned' || status === 'dismissed') && (
        <p className="text-sm text-muted-foreground">Closed. If the source sends it again, the case reopens.</p>
      )}
      {(claim.error ?? resolve.error) && <p className="text-sm text-danger-ink" role="alert">{problemText(claim.error ?? resolve.error)}</p>}
    </Card>
  )
}

// Ops: what's coming in, per kind per day, what was refused, and how far behind Slack is.
export function AlertIntakePage() {
  const { data, error, isPending } = useQuery({ queryKey: ['alert-intake'], queryFn: () => api<AlertIntake>('GET', '/alerts/intake') })
  return (
    <div className="flex flex-col gap-4">
      <Link to="/alerts" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground"><ArrowLeft className="size-4" aria-hidden /> Alerts</Link>
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Alert intake</h1>
        <p className="mt-1 text-sm text-muted-foreground">The last 7 days. A kind that floods the queue shows here first.</p>
      </div>
      {isPending ? <Card><SkeletonRows rows={6} /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <>
          <div className="grid grid-cols-4 gap-4">
            {SEVERITIES.map((s) => (
              <Card key={s} className="gap-1 bg-tint p-4">
                <span className="text-xs text-muted-foreground">Open, {s}</span>
                <span className="text-2xl font-semibold tabular-nums">{data.open_by_severity[s] ?? 0}</span>
              </Card>
            ))}
          </div>
          <VolumeChart intake={data} />
          <div className="grid grid-cols-2 items-start gap-4">
            <Block title="Refused before they became alerts" note="Unsigned, badly signed or malformed">
              <MiniTable head={['Route', 'Why', 'Count', 'Last']} rows={data.refusals.map((r) => [r.route, r.reason.replaceAll('_', ' '), String(r.refused), exactTime(r.last_at)])} />
            </Block>
            <Block title="Replies to Slack" icon={<MessageSquare className="size-4" aria-hidden />}>
              {!data.slack.configured ? <p className="text-sm text-muted-foreground">Slack intake isn't configured.</p> : (
                <dl className="grid grid-cols-2 gap-y-1 text-sm">
                  <dt className="text-muted-foreground">Waiting to post</dt><dd className="font-medium">{data.slack.pending}</dd>
                  <dt className="text-muted-foreground">Oldest waiting</dt><dd className="font-medium">{data.slack.lag_seconds == null ? 'None' : `${Math.round(data.slack.lag_seconds)}s`}</dd>
                  <dt className="text-muted-foreground">Posted</dt><dd className="font-medium">{data.slack.sent}</dd>
                  {data.slack.last_error && <><dt className="text-muted-foreground">Last error</dt><dd className="text-danger-ink">{data.slack.last_error}</dd></>}
                </dl>
              )}
            </Block>
          </div>
        </>
      )}
    </div>
  )
}

// Small multiples: one row per kind, a bar per day, one hue. The same numbers are in the table.
function VolumeChart({ intake }: { intake: AlertIntake }) {
  const days = Array.from({ length: 8 }, (_, n) => new Date(new Date(intake.since).getTime() + n * 86400_000).toISOString().slice(0, 10))
  const kinds = new Map<string, { title: string; byDay: Record<string, number>; total: number }>()
  for (const v of intake.volume) {
    const row = kinds.get(v.kind) ?? { title: v.kind_title, byDay: {}, total: 0 }
    row.byDay[v.day.slice(0, 10)] = (row.byDay[v.day.slice(0, 10)] ?? 0) + v.raised
    row.total += v.raised
    kinds.set(v.kind, row)
  }
  const rows = [...kinds.entries()].sort((x, y) => y[1].total - x[1].total)
  const peak = Math.max(1, ...rows.flatMap(([, r]) => Object.values(r.byDay)))
  const [table, setTable] = useState(false)
  const W = 16, GAP = 2, H = 32
  return (
    <Block title="Alerts raised per kind, per day" note={`Each bar is one day, ${days[0]} to ${days[days.length - 1]}; tallest is ${peak}`}>
      <div className="mb-2 flex justify-end">
        <Button variant="ghost" size="sm" onClick={() => setTable(!table)}>{table ? 'Show chart' : 'Show as table'}</Button>
      </div>
      {rows.length === 0 ? <p className="text-sm text-muted-foreground">No alerts in the last 7 days.</p> : table ? (
        <MiniTable head={['Kind', ...days.map((d) => d.slice(5)), 'Total']} rows={rows.map(([, r]) => [r.title, ...days.map((d) => String(r.byDay[d] ?? 0)), String(r.total)])} />
      ) : (
        <ul className="flex flex-col gap-2">
          {rows.map(([kind, r]) => (
            <li key={kind} className="grid grid-cols-6 items-end gap-3 text-sm">
              <span className="col-span-2 truncate pb-1">{r.title}</span>
              <svg role="img" aria-label={`${r.title}: ${r.total} in 7 days`} viewBox={`0 0 ${days.length * (W + GAP)} ${H}`} className="col-span-3 h-8 w-full" preserveAspectRatio="none">
                <line x1={0} x2={days.length * (W + GAP)} y1={H - 0.5} y2={H - 0.5} className="stroke-border" />
                {days.map((d, n) => {
                  const count = r.byDay[d] ?? 0
                  const h = count === 0 ? 0 : Math.max(2, (count / peak) * (H - 2))
                  return (
                    <g key={d}>
                      <rect x={n * (W + GAP)} y={0} width={W} height={H} className="fill-transparent"><title>{`${r.title}, ${d}: ${count}`}</title></rect>
                      {count > 0 && <rect x={n * (W + GAP)} y={H - h} width={W} height={h} rx={2} className="pointer-events-none fill-brand"><title>{`${r.title}, ${d}: ${count}`}</title></rect>}
                    </g>
                  )
                })}
              </svg>
              <span className="pb-1 text-right tabular-nums text-muted-foreground">{r.total}</span>
            </li>
          ))}
        </ul>
      )}
    </Block>
  )
}

// Severity and SLA per kind, as versions ops publish with a note. Compliance reads it.
export function AlertSeverityPage() {
  const user = currentUser()
  const queryClient = useQueryClient()
  const { data, error, isPending } = useQuery({ queryKey: ['alert-policies'], queryFn: () => api<AlertPolicies>('GET', '/alert-policies') })
  const [draft, setDraft] = useState<Record<string, Severity>>({})
  const [slas, setSlas] = useState<Record<string, string>>({})
  const [newKind, setNewKind] = useState('')
  const [note, setNote] = useState('')
  const publish = useMutation({
    mutationFn: () => {
      const current = data!.current
      const sla: Record<string, number> = {}
      for (const s of SEVERITIES) sla[s] = Number(slas[s] ?? current.sla_minutes[s])
      return api('POST', '/alert-policies', {
        based_on_version: current.version, severities: { ...current.severities, ...draft }, sla_minutes: sla, note: note.trim(),
      })
    },
    onSuccess: () => { setDraft({}); setSlas({}); setNote(''); queryClient.invalidateQueries() },
  })
  if (isPending) return <Card><SkeletonRows rows={8} /></Card>
  if (error) return <Card><ErrorState error={error} /></Card>
  const canPublish = user.role === 'ops_admin'
  const current = data.current
  const kinds = [...data.kinds.map((k) => k.kind), ...Object.keys(draft).filter((k) => !(k in current.severities))]
  const changed = Object.keys(draft).length > 0 || SEVERITIES.some((s) => slas[s] !== undefined && Number(slas[s]) !== current.sla_minutes[s])
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Alert severity</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Each alert kind's severity and SLA. Unknown kinds are always high. {current.built_in ? 'The built-in set is in force.' : `Version ${current.version}, published by ${current.published_by} ${current.published_at ? ago(current.published_at) : ''}.`}
        </p>
      </div>
      <div className="grid grid-cols-3 items-start gap-4">
        <Card className="col-span-2 p-0">
          <Table>
            <TableHeader><TableRow><TableHead>Kind</TableHead><TableHead>Severity</TableHead></TableRow></TableHeader>
            <TableBody>
              {kinds.map((kind) => {
                const value = draft[kind] ?? current.severities[kind]
                return (
                  <TableRow key={kind} className={draft[kind] ? 'bg-brand-soft/50' : undefined}>
                    <TableCell><span className="font-medium">{data.kinds.find((k) => k.kind === kind)?.title ?? kind}</span> <code className="text-xs text-muted-foreground">{kind}</code></TableCell>
                    <TableCell className="w-48">
                      {canPublish
                        ? <Choice label={`Severity for ${kind}`} value={value} onChange={(v) => setDraft({ ...draft, [kind]: v as Severity })} options={SEVERITIES.map((s) => ({ value: s, label: SEVERITY_WORDS[s] }))} />
                        : <SeverityPill severity={value} />}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </Card>
        <div className="flex flex-col gap-4">
          <Card className="gap-2 p-4">
            <h2 className="text-sm font-semibold">SLA per severity</h2>
            {SEVERITIES.map((s) => (
              <label key={s} className="flex items-center justify-between gap-3 text-sm">
                <SeverityPill severity={s} />
                {canPublish
                  ? <span className="flex items-center gap-2"><Input className="w-20 text-right" inputMode="numeric" value={slas[s] ?? String(current.sla_minutes[s])} onChange={(ev) => setSlas({ ...slas, [s]: ev.target.value })} aria-label={`${s} SLA in minutes`} /> min</span>
                  : <span>{slaWords(current.sla_minutes[s] ?? 0)}</span>}
              </label>
            ))}
          </Card>
          {canPublish && (
            <Card className="gap-2 p-4">
              <h2 className="text-sm font-semibold">Publish a new version</h2>
              <label className="flex flex-col gap-1 text-sm font-medium">Add a kind
                <span className="flex gap-2">
                  <Input value={newKind} onChange={(ev) => setNewKind(ev.target.value.toLowerCase().replace(/[^a-z0-9_]/g, '_'))} placeholder="e.g. chip_dumping" />
                  <Button variant="outline" disabled={!newKind || newKind in current.severities} onClick={() => { setDraft({ ...draft, [newKind]: 'medium' }); setNewKind('') }}>Add</Button>
                </span>
              </label>
              <label className="flex flex-col gap-1 text-sm font-medium">Note
                <Textarea value={note} onChange={(ev) => setNote(ev.target.value)} rows={3} placeholder="Why this grading" />
              </label>
              <Button disabled={!changed || !note.trim() || publish.isPending} onClick={() => publish.mutate()}>Publish version {current.version + 1}</Button>
              <p className="text-xs text-muted-foreground">{!changed ? 'Change a severity or SLA first.' : !note.trim() ? 'Add a note to enable Publish.' : 'Open alerts re-sort under the new version.'}</p>
              {publish.error && <p className="text-sm text-danger-ink" role="alert">{problemText(publish.error)}</p>}
            </Card>
          )}
          {data.history.some((p) => !p.built_in) && (
            <Block title="History">
              <ul className="flex flex-col gap-2 text-sm">
                {data.history.filter((p) => !p.built_in).map((p) => (
                  <li key={p.version}><span className="font-medium">v{p.version}</span> by {p.published_by} · {p.published_at && exactTime(p.published_at)}<p className="text-muted-foreground">{p.note}</p></li>
                ))}
              </ul>
            </Block>
          )}
        </div>
      </div>
    </div>
  )
}

// The customer's facts in brief, so near-identical alerts read apart: amber where it's worth a
// look, muted where it can't be known. Nothing shown is a guess.
function FactChips({ facts }: { facts: AlertItem['facts'] }) {
  if (!facts) return null
  const chips: { text: string; tone: 'attention' | 'neutral' }[] = []
  if (facts.accounts_at_address != null && facts.accounts_at_address > 1) chips.push({ text: `${facts.accounts_at_address} accounts at this address`, tone: 'attention' })
  if (facts.multiple_accounts === 'yes') chips.push({ text: 'Holds other accounts', tone: 'attention' })
  if (facts.name_on_payment === 'mismatch') chips.push({ text: 'Name on payment differs', tone: 'attention' })
  if (facts.multiple_accounts === 'not_available' || facts.name_on_payment === 'not_available') chips.push({ text: 'Some facts not available', tone: 'neutral' })
  if (chips.length === 0) return null
  return <span className="mt-1 flex flex-wrap gap-1">{chips.map((c) => <Pill key={c.text} tone={c.tone} outline>{c.text}</Pill>)}</span>
}
