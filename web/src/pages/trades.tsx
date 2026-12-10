// Trade reviews: suspicious trading as a case with its evidence package (the trades, the promo
// terms in force, the checks that flagged it). A reviewer decides it or escalates it to a named ops
// owner; "void promo" and "restrict" only propose account actions. Nothing closes on its own.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { AlarmClock, ArrowLeft, ChevronDown, CircleAlert, Link2, Send } from 'lucide-react'
import { useState } from 'react'
import { Link, useParams } from 'react-router'
import { api, ApiError, currentUser } from '@/api/client'
import { Choice } from '@/components/choice'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import { ago, exactTime, statusWord, usd, agoPhrase } from '@/lib/format'
import {
  OUTCOME_OPTIONS, outcomeWord, price, reasonWord, STATUS_WORDS, triggerWord,
  type TradeCheckResult, type TradeDecidedPage, type TradeReviewPage, type TradeReviewQueue, type TradeReviewSummary, type TradeRules,
} from '@/lib/trades'
import { cn } from '@/lib/utils'
import { Block, Fact } from '@/pages/processor-case'
import { AgentPanel } from '@/components/agent-panel'

// A trade's time in a table cell: month, day and time, the full time on hover.
const shortTime = (iso: string) => new Date(iso).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'That failed.'
}

function ReviewStatus({ r }: { r: TradeReviewSummary }) {
  if (r.overdue) return <Pill tone="danger"><AlarmClock className="size-3" aria-hidden />Past SLA</Pill>
  if (r.status === 'decided' && r.outcome) return <Pill tone="neutral">{outcomeWord(r.outcome)}</Pill>
  return <StatusPill status={r.status} />
}

function Reasons({ codes }: { codes: string[] }) {
  if (codes.length === 0) return <span className="text-muted-foreground">Latest checks pass</span>
  return <span className="flex flex-wrap gap-1">{codes.map((c) => <Pill key={c} tone="attention" outline>{reasonWord(c)}</Pill>)}</span>
}

export function TradeReviewsPage() {
  const [state, setState] = useState<'open' | 'overdue' | 'decided' | 'all'>('open')
  const list = useQuery({
    queryKey: ['trade-reviews', state],
    queryFn: () => api<TradeReviewQueue>('GET', `/trade-reviews?state=${state}`),
  })
  const tabs = { open: 'Open', overdue: 'Past SLA', decided: 'Decided', all: 'All' } as const
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Trade reviews</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Flagged trading. Each review holds the customer's withdrawals until a person decides it.
        </p>
      </div>
      {list.data && list.data.overdue > 0 && state !== 'overdue' && (
        <button type="button" onClick={() => setState('overdue')}
          className="flex w-fit items-center gap-2 rounded-xl border border-danger bg-danger-soft px-4 py-2 text-sm text-danger-ink">
          <AlarmClock className="size-4" aria-hidden />
          <span><span className="font-semibold">{list.data.overdue} escalation{list.data.overdue === 1 ? '' : 's'} past SLA.</span> The ops owner hasn't decided; see them.</span>
        </button>
      )}
      <div className="flex gap-1" role="tablist" aria-label="Which reviews">
        {(Object.keys(tabs) as (keyof typeof tabs)[]).map((s) => (
          <button key={s} role="tab" aria-selected={state === s} onClick={() => setState(s)}
            className={state === s ? 'rounded-md bg-brand-soft px-3 py-1.5 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-muted'}>
            {tabs[s]}
          </button>
        ))}
      </div>
      <Card className="p-0">
        {list.isPending ? <SkeletonRows rows={5} />
          : list.error ? <ErrorState error={list.error} />
            : list.data.items.length === 0 ? <EmptyState title={state === 'overdue' ? 'Nothing past its SLA' : 'No trade reviews'}>Reviews open when the trade checks flag a customer.</EmptyState>
              : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Customer</TableHead><TableHead>Why</TableHead><TableHead>Status</TableHead>
                      <TableHead>Owner</TableHead><TableHead>SLA</TableHead><TableHead>Opened</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {list.data.items.map((r) => (
                      <TableRow key={r.id} className="hover:bg-brand-soft/50">
                        <TableCell><Link to={`/trade-reviews/${r.id}`} className="font-medium text-link hover:underline">{r.customer_id}</Link></TableCell>
                        <TableCell><Reasons codes={r.reasons} /></TableCell>
                        <TableCell><ReviewStatus r={r} /></TableCell>
                        <TableCell>{r.assignee_id ?? <span className="text-muted-foreground">Unclaimed</span>}</TableCell>
                        <TableCell className={cn(r.overdue && 'font-medium text-danger-ink')}>
                          {r.sla_due_at ? <span title={exactTime(r.sla_due_at)}>{r.overdue ? `${ago(r.sla_due_at)} over` : `due ${exactTime(r.sla_due_at)}`}</span> : <span className="text-muted-foreground">—</span>}
                        </TableCell>
                        <TableCell className="text-muted-foreground"><span title={exactTime(r.opened_at)}>{agoPhrase(r.opened_at)}</span></TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
      </Card>
    </div>
  )
}

export function TradeReviewView() {
  const { id = '' } = useParams()
  const { data, error, isPending } = useQuery({
    queryKey: ['trade-review', id],
    queryFn: () => api<TradeReviewPage>('GET', `/trade-reviews/${id}`),
  })
  return (
    <div className="flex flex-col gap-4">
      <Link to="/trade-reviews" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Trade reviews
      </Link>
      {isPending ? <Card><SkeletonRows rows={8} /></Card> : error ? <Card><ErrorState error={error} /></Card> : <ReviewDetail page={data} />}
    </div>
  )
}

function ReviewDetail({ page }: { page: TradeReviewPage }) {
  const r = page.review
  const failing = page.latest?.results.filter((c) => c.outcome === 'fail') ?? []
  const others = page.group.filter((m) => m.case_id !== r.id)
  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <p className="text-sm text-muted-foreground">
          Trade review · <Link to={`/customers/${encodeURIComponent(r.customer_id)}`} className="font-medium text-link hover:underline">{r.customer_id}</Link>
          {others.length > 0 && <> · <Link2 className="inline size-3.5" aria-hidden /> linked with {others.length} other account{others.length === 1 ? '' : 's'}</>}
        </p>
        <h1 className="mt-1 text-3xl font-semibold tracking-tight">{r.reasons.length ? r.reasons.map(reasonWord).join(', ') : 'Latest checks pass'}</h1>
        <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
          <Fact label="Status"><ReviewStatus r={r} /></Fact>
          <Fact label="Owner">{page.case.assignee_id ?? 'Unclaimed'}</Fact>
          {r.sla_due_at && <Fact label="SLA">{exactTime(r.sla_due_at)}</Fact>}
          <Fact label="Opened">{exactTime(r.opened_at)}</Fact>
          <Fact label="Withdrawals">Held until decided</Fact>
        </div>
      </Card>

      {r.overdue && (
        <div className="flex gap-2 rounded-xl border border-danger bg-danger-soft p-4 text-sm text-danger-ink" role="status">
          <AlarmClock className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span><span className="font-semibold">Past its SLA.</span> Escalated to {r.escalated_to}, due {exactTime(r.sla_due_at!)}, and not yet decided. It stays open until someone decides it.</span>
        </div>
      )}
      {page.latest && !page.latest.failed && r.status !== 'decided' && (
        <div className="flex gap-2 rounded-xl border border-attention bg-attention-soft p-4 text-sm text-attention-ink" role="status">
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span>The latest run of the checks passes ({triggerWord(page.latest.trigger).toLowerCase()}). The review still needs a person's decision.</span>
        </div>
      )}

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          <Block title="What the checks found" note={page.latest ? `Run ${exactTime(page.latest.ran_at)} · rules v${page.latest.policy_version}` : undefined}>
            <div className="flex flex-col gap-3">
              {(page.latest?.results ?? []).map((c) => <CheckLine key={c.check} c={c} />)}
            </div>
          </Block>
          <TradesBlock page={page} />
          {page.terms.length > 0 && (
            <Block title="Promo terms" note="Each trade is judged under the version in force when it was placed">
              <table className="w-full text-sm">
                <thead><tr className="border-b text-left text-xs text-muted-foreground">
                  <th className="py-2 pr-3 font-medium">Promo</th><th className="px-3 py-2 font-medium">Turnover</th>
                  <th className="px-3 py-2 font-medium">Eligible markets</th><th className="px-3 py-2 font-medium">Min price</th><th className="py-2 pl-3 font-medium">In force from</th>
                </tr></thead>
                <tbody>
                  {page.terms.map((t) => (
                    <tr key={`${t.promo_id}-${t.version}`} className="border-b last:border-b-0">
                      <td className="py-2 pr-3">{t.name} <span className="text-muted-foreground">v{t.version}</span></td>
                      <td className="px-3 py-2 tabular-nums">{t.turnover_multiple}x</td>
                      <td className="px-3 py-2">{t.eligible_market_types.map(statusWord).join(', ')}</td>
                      <td className="px-3 py-2 tabular-nums">{price(t.min_price)}</td>
                      <td className="py-2 pl-3 text-muted-foreground">{exactTime(t.effective_from)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Block>
          )}
          {page.group.length > 1 && <GroupBlock page={page} />}
          <AgentPanel caseId={page.review.id} />
          <Block title="Runs of the checks" note="Newest first; each is kept as it was">
            <ul className="flex flex-col gap-1.5 text-sm">
              {page.runs.map((run) => (
                <li key={run.id} className="flex justify-between gap-4">
                  <span>{run.failed ? <Pill tone="attention" outline>Flagged</Pill> : <Pill tone="success" outline>Passed</Pill>} <span className="text-muted-foreground">{triggerWord(run.trigger)}</span></span>
                  <span className="text-muted-foreground">{exactTime(run.ran_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
          <Block title="Case history">
            <ul className="flex flex-col gap-1.5 text-sm">
              {page.audit.map((e, i) => (
                <li key={i} className="flex justify-between gap-4">
                  <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                  <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
        </div>
        <div className="sticky top-4 flex flex-col gap-4">
          <ActionPanel page={page} failing={failing.length} />
          {page.notices.length > 0 && (
            <Card className="gap-2 p-4 text-sm">
              <h2 className="flex items-center gap-2 font-semibold"><Send className="size-4" aria-hidden /> Slack notice</h2>
              {page.notices.map((n, i) => (
                <div key={i} className="flex flex-col gap-1">
                  <span>{n.sent_at ? <Pill tone="success">Sent to #{n.channel}</Pill> : <Pill tone="attention">Not sent yet</Pill>}</span>
                  {!n.sent_at && <span className="text-xs text-muted-foreground">{n.attempts} attempt{n.attempts === 1 ? '' : 's'}{n.last_error && `: ${n.last_error}`}. Retried with backoff.</span>}
                  <p className="text-xs text-muted-foreground">{n.text}</p>
                </div>
              ))}
            </Card>
          )}
        </div>
      </div>
    </>
  )
}

function CheckLine({ c }: { c: TradeCheckResult }) {
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center justify-between gap-3">
        <span className="text-sm font-medium">{c.title}</span>
        {c.outcome === 'pass' ? <Pill tone="success">Pass</Pill> : <Pill tone="attention">Flagged</Pill>}
      </div>
      {c.reasons.map((reason, i) => (
        <p key={i} className="text-sm text-muted-foreground">
          {reason.message}
          {reason.trade_ids.length > 0 && <span className="block text-xs">Trades: {reason.trade_ids.slice(0, 8).join(', ')}{reason.trade_ids.length > 8 && ` and ${reason.trade_ids.length - 8} more`}</span>}
        </p>
      ))}
    </div>
  )
}

function TradesBlock({ page }: { page: TradeReviewPage }) {
  const [all, setAll] = useState(false)
  const cited = page.trades.filter((t) => t.cited)
  const shown = all ? page.trades : cited.length ? cited : page.trades.slice(-20)
  // Whether each promo trade counted toward turnover, and why not, as the turnover check recorded.
  const turnover = page.latest?.results.find((c) => c.check === 'promo_turnover')
  const counted = new Map<string, { counted: boolean; why?: string }>()
  for (const row of (turnover?.evidence as { trades?: { trade_id: string; counted: boolean; why?: string }[] } | undefined)?.trades ?? []) {
    counted.set(row.trade_id, row)
  }
  return (
    <Block title="Trades" note={`${cited.length} named by the checks, of ${page.trades.length} on file`}>
      <div className="flex flex-col gap-2">
        <div className="max-h-96 overflow-auto" tabIndex={0} role="region" aria-label="Trades">
          <table className="w-full text-sm">
            <thead className="sticky top-0 bg-card"><tr className="border-b text-left text-xs text-muted-foreground">
              <th className="py-2 pr-3 font-medium">Market and trade</th><th className="px-3 py-2 text-right font-medium">Stake</th>
              <th className="px-3 py-2 text-right font-medium">Price</th><th className="px-3 py-2 font-medium">Placed</th>
              {counted.size > 0 && <th className="py-2 pl-3 font-medium">Promo turnover</th>}
            </tr></thead>
            <tbody>
              {shown.map((t) => (
                <tr key={t.id} className={cn('border-b last:border-b-0', t.cited && 'bg-attention-soft/40')}>
                  <td className="py-2 pr-3">
                    {t.market}
                    <span className="block text-xs text-muted-foreground">
                      {statusWord(t.market_type)}{t.market_status === 'void' && ' · voided'} · <code>{t.id}</code>
                      {t.customer_id !== page.review.customer_id && <> · {t.customer_id}</>}
                      {t.promo_id && counted.size === 0 && <> · promo {t.promo_id}</>}
                    </span>
                  </td>
                  <td className="px-3 py-2 text-right whitespace-nowrap tabular-nums">{t.side === 'buy' ? 'Buy' : 'Sell'} {usd(t.stake_cents)}</td>
                  <td className="px-3 py-2 text-right tabular-nums">{price(t.price)}</td>
                  <td className="px-3 py-2 whitespace-nowrap text-muted-foreground"><span title={exactTime(t.placed_at)}>{shortTime(t.placed_at)}</span></td>
                  {counted.size > 0 && (
                    <td className="py-2 pl-3">
                      {!counted.has(t.id) ? <span className="text-muted-foreground">—</span>
                        : counted.get(t.id)!.counted ? <Pill tone="success" outline>Counts</Pill>
                          : <span className="text-xs text-attention-ink">{counted.get(t.id)!.why}</span>}
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {page.trades.length > shown.length || all ? (
          <Button variant="ghost" size="sm" className="w-fit" onClick={() => setAll(!all)}>{all ? 'Show only the trades the checks name' : `Show all ${page.trades.length} trades`}</Button>
        ) : null}
      </div>
    </Block>
  )
}

function GroupBlock({ page }: { page: TradeReviewPage }) {
  return (
    <Block title="Linked accounts" note="One review per customer, sharing this evidence" icon={<Link2 className="size-4 text-muted-foreground" aria-hidden />}>
      <div className="flex flex-col gap-3">
        <ul className="flex flex-col gap-1.5 text-sm">
          {page.group.map((m) => (
            <li key={m.case_id} className="flex items-center justify-between gap-4">
              {m.case_id === page.review.id
                ? <span className="font-medium">{m.customer_id} <span className="text-muted-foreground">(this review)</span></span>
                : <Link to={`/trade-reviews/${m.case_id}`} className="text-link hover:underline">{m.customer_id}</Link>}
              {/* A member's reasons show only where they differ from this review's, which they usually share. */}
              <span className="flex items-center gap-2">
                {m.reasons.join() !== page.review.reasons.join() && <Reasons codes={m.reasons} />}
                <StatusPill status={m.status} />
              </span>
            </li>
          ))}
        </ul>
        {/* The pairs are the proof behind the flag above; closed by default so the page leads with
            who is linked, and opens to every pair. */}
        {page.shared_pairs.length > 0 && (
          <details className="group">
          <summary className="flex w-fit cursor-pointer list-none items-center gap-1 text-sm font-medium text-link hover:underline [&::-webkit-details-marker]:hidden">
            Show the {page.shared_pairs.length} opposing position{page.shared_pairs.length === 1 ? '' : 's'}
            <ChevronDown className="size-3.5 transition-transform group-open:rotate-180" aria-hidden />
          </summary>
          <div className="mt-2 max-h-72 overflow-auto" tabIndex={0} role="region" aria-label="Opposing positions across the group">
            <table className="w-full text-sm">
              <thead className="sticky top-0 bg-card"><tr className="border-b text-left text-xs text-muted-foreground">
                <th className="py-2 pr-3 font-medium">Market</th><th className="px-3 py-2 font-medium">One side</th><th className="py-2 pl-3 font-medium">Other side</th>
              </tr></thead>
              <tbody>
                {page.shared_pairs.slice(0, 50).map((p, i) => (
                  <tr key={i} className="border-b last:border-b-0">
                    <td className="py-2 pr-3">{String(p.market)}</td>
                    <td className="px-3 py-2">{String(p.customer_id)} · {String(p.side)} {usd(Number(p.stake_cents))}</td>
                    <td className="py-2 pl-3">{String(p.linked_customer_id)} · {usd(Number(p.linked_stake_cents))} <span className="text-muted-foreground">({String(p.linked_via)})</span></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          </details>
        )}
      </div>
    </Block>
  )
}

function ActionPanel({ page, failing }: { page: TradeReviewPage; failing: number }) {
  const queryClient = useQueryClient()
  const user = currentUser()
  const id = page.review.id
  const status = page.case.status
  const mine = page.case.assignee_id === user.id
  const [mode, setMode] = useState<'decide' | 'escalate'>('decide')
  const [owner, setOwner] = useState<string>()
  const [outcome, setOutcome] = useState<string>()
  const [bonus, setBonus] = useState<string>()
  const [note, setNote] = useState('')
  const [decided, setDecided] = useState<TradeDecidedPage['decided'] | null>(null)
  const done = () => { setNote(''); queryClient.invalidateQueries() }
  const claim = useMutation({ mutationFn: () => api('POST', `/trade-reviews/${id}/claim`), onSuccess: done })
  const escalate = useMutation({ mutationFn: () => api('POST', `/trade-reviews/${id}/escalate`, { owner_id: owner, note: note.trim() }), onSuccess: done })
  const decide = useMutation({
    mutationFn: () => api<TradeDecidedPage>('POST', `/trade-reviews/${id}/decision`, { outcome, note: note.trim(), bonus_id: outcome === 'void_promo' ? bonus : null }),
    onSuccess: (out) => { setDecided(out.decided); done() },
  })
  const error = claim.error ?? escalate.error ?? decide.error
  const canDecide = (status === 'under_review' || status === 'escalated') && mine
  const ready = mode === 'escalate' ? owner && note.trim() : outcome && note.trim() && (outcome !== 'void_promo' || bonus)
  return (
    <Card className="gap-3 p-4">
      <h2 className="text-sm font-semibold">{STATUS_WORDS[status] ?? statusWord(status)}</h2>
      {status === 'opened' && <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim to review</Button>}
      {(status === 'under_review' || status === 'escalated') && !mine && <p className="text-sm text-muted-foreground">{page.case.assignee_id} owns this review.</p>}
      {status === 'escalated' && page.escalation_note && (
        <p className="rounded-md bg-muted p-3 text-sm"><span className="text-muted-foreground">From {page.escalated_by}: </span>{page.escalation_note}</p>
      )}
      {canDecide && (
        <>
          {status === 'under_review' && (
            <div className="flex gap-1" role="tablist" aria-label="Decide or escalate">
              {(['decide', 'escalate'] as const).map((m) => (
                <button key={m} role="tab" aria-selected={mode === m} onClick={() => setMode(m)}
                  className={mode === m ? 'rounded-md bg-brand-soft px-3 py-1 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1 text-sm text-muted-foreground hover:bg-muted'}>
                  {m === 'decide' ? 'Decide' : 'Escalate to ops'}
                </button>
              ))}
            </div>
          )}
          {mode === 'escalate' && status === 'under_review' ? (
            <>
              <Choice label="Ops owner" placeholder="Choose an ops owner…" value={owner} onChange={setOwner} options={page.ops_owners.map((o) => ({ value: o, label: o }))} />
              <p className="text-xs text-muted-foreground">They get a Slack notice and an SLA. If they don't answer in time, the risk lead sees it.</p>
            </>
          ) : (
            <>
              <Choice label="Outcome" placeholder="Choose an outcome…" value={outcome} onChange={setOutcome} options={OUTCOME_OPTIONS} />
              {outcome === 'void_promo' && (
                page.bonuses.length
                  ? <Choice label="Bonus to void" placeholder="Choose the bonus…" value={bonus} onChange={setBonus} options={page.bonuses.map((b) => ({ value: b.id, label: `${b.id} · ${usd(b.amount_cents)} · ${b.promo_id}` }))} />
                  : <p className="text-sm text-danger-ink">This customer has no bonus granted under a promo.</p>
              )}
              {outcome && outcome !== 'no_action' && <p className="text-xs text-muted-foreground">This proposes an account action; someone allowed to approve it does, and nothing changes until then.</p>}
              {outcome === 'no_action' && failing > 0 && <p className="text-xs text-attention-ink">{failing} check{failing === 1 ? '' : 's'} still flag this customer; say why no action is right.</p>}
            </>
          )}
          <label className="text-sm font-medium" htmlFor="trade-note">Note</label>
          <Textarea id="trade-note" value={note} onChange={(e) => setNote(e.target.value)} rows={3}
            placeholder={mode === 'escalate' && status === 'under_review' ? 'What should the owner look at?' : 'What you found and why'} />
          <Button disabled={!ready || escalate.isPending || decide.isPending}
            onClick={() => (mode === 'escalate' && status === 'under_review' ? escalate.mutate() : decide.mutate())}>
            {mode === 'escalate' && status === 'under_review' ? 'Escalate' : 'Record decision'}
          </Button>
        </>
      )}
      {status === 'decided' && (
        <p className="text-sm">
          <span className="font-medium">{outcomeWord(page.review.outcome ?? '')}</span> by {page.decided_by}
          {page.decided_at && <span className="text-muted-foreground"> · {exactTime(page.decided_at)}</span>}
          {page.decision_note && <span className="block text-muted-foreground">“{page.decision_note}”</span>}
        </p>
      )}
      {decided?.proposal?.action_id && (
        <Link to={`/account-actions/${decided.proposal.action_id}`} className="rounded-md bg-brand-soft p-3 text-sm text-brand-ink underline" role="status">
          Account action proposed: open it
        </Link>
      )}
      {error && <p className="text-sm text-danger-ink" role="alert">{problemText(error)}</p>}
    </Card>
  )
}

// The trade rules: thresholds as published versions, and every promo's terms.
export function TradeRulesPage() {
  const queryClient = useQueryClient()
  const canPublish = currentUser().role === 'ops_admin'
  const { data, error, isPending } = useQuery({ queryKey: ['trade-rules'], queryFn: () => api<TradeRules>('GET', '/trade-rules') })
  const [draft, setDraft] = useState<Record<string, string>>({})
  const [note, setNote] = useState('')
  const publish = useMutation({
    mutationFn: () => api('POST', '/trade-rules', {
      based_on_version: data!.current.version, note: note.trim(),
      thresholds: Object.fromEntries(data!.fields.map((f) => [f.name, Number(draft[f.name] ?? data!.current.thresholds[f.name])])),
    }),
    onSuccess: () => { setDraft({}); setNote(''); queryClient.invalidateQueries({ queryKey: ['trade-rules'] }) },
  })
  if (isPending) return <Card><SkeletonRows rows={6} /></Card>
  if (error) return <Card><ErrorState error={error} /></Card>
  const changed = data.fields.some((f) => draft[f.name] !== undefined && Number(draft[f.name]) !== data.current.thresholds[f.name])
  return (
    <div className="flex flex-col gap-6 pt-2">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Trade rules</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          The thresholds the trade checks use, and each promo's terms as your platform sends them.
        </p>
      </div>
      <div className="grid grid-cols-5 items-start gap-4">
        <Card className="col-span-3 gap-3 p-4">
          <p className="text-xs text-muted-foreground">{data.current.version === 0 ? 'Built-in rules (no version published yet)' : `v${data.current.version} by ${data.current.published_by}`}</p>
          <div className="flex flex-col gap-2">
            {data.fields.map((f) => (
              <div key={f.name} className="grid grid-cols-3 items-center gap-3">
                <label htmlFor={`rule-${f.name}`} className="col-span-2 text-sm">{f.label}</label>
                <div className="flex items-center gap-2">
                  <Input id={`rule-${f.name}`} type="number" min={f.min} max={f.max} readOnly={!canPublish} className="w-28 tabular-nums"
                    value={draft[f.name] ?? String(data.current.thresholds[f.name])} onChange={(e) => setDraft({ ...draft, [f.name]: e.target.value })} />
                  <span className="text-xs text-muted-foreground">{f.unit}</span>
                </div>
              </div>
            ))}
          </div>
          {canPublish && (
            <>
              <label className="text-sm font-medium" htmlFor="rules-note">What changed, and why</label>
              <Input id="rules-note" value={note} onChange={(e) => setNote(e.target.value)} placeholder="e.g. Tighter window after last month's ring" />
              <div className="flex items-center gap-2">
                <Button disabled={!changed || !note.trim() || publish.isPending} onClick={() => publish.mutate()}>Publish v{data.current.version + 1}</Button>
                <span className="text-xs text-muted-foreground">{!changed ? 'Change a threshold to publish.' : !note.trim() ? 'Add a note to publish.' : 'Ready.'}</span>
              </div>
            </>
          )}
          {publish.error && <p className="text-sm text-danger-ink" role="alert">{problemText(publish.error)}</p>}
        </Card>
        <Card className="col-span-2 gap-2 p-4 text-sm">
          <h2 className="font-semibold">Versions</h2>
          <ul className="flex flex-col gap-2">
            {data.history.map((h) => (
              <li key={h.version} className="border-b pb-2 last:border-b-0">
                <span className="flex items-center justify-between gap-2">
                  <span>{h.version === 0 ? 'Built-in' : `v${h.version}`}{h.version === data.current.version && <> <Pill tone="success">In force</Pill></>}</span>
                  {h.published_at && <span className="text-xs text-muted-foreground">{exactTime(h.published_at)}</span>}
                </span>
                {h.note && <span className="block text-xs text-muted-foreground">{h.published_by} · {h.note}</span>}
              </li>
            ))}
          </ul>
        </Card>
      </div>
      <section className="flex flex-col gap-3" aria-labelledby="promos-title">
        <h2 id="promos-title" className="text-lg font-semibold">Promo terms</h2>
        <Card className="p-0">
          {data.promos.length === 0 ? <EmptyState title="No promo terms yet">Your platform sends them to PUT /ingest/promos/{'{id}'}.</EmptyState> : (
            <Table>
              <TableHeader><TableRow>
                <TableHead>Promo</TableHead><TableHead>Version</TableHead><TableHead>Turnover</TableHead><TableHead>Eligible markets</TableHead><TableHead>Min price</TableHead><TableHead>In force from</TableHead>
              </TableRow></TableHeader>
              <TableBody>
                {data.promos.map((t) => (
                  <TableRow key={`${t.promo_id}-${t.version}`}>
                    <TableCell>{t.name}<span className="block text-xs text-muted-foreground">{t.promo_id}</span></TableCell>
                    <TableCell>v{t.version}</TableCell>
                    <TableCell className="tabular-nums">{t.turnover_multiple}x</TableCell>
                    <TableCell>{t.eligible_market_types.map(statusWord).join(', ')}</TableCell>
                    <TableCell className="tabular-nums">{price(t.min_price)}</TableCell>
                    <TableCell className="text-muted-foreground">{exactTime(t.effective_from)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Card>
      </section>
    </div>
  )
}
