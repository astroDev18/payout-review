import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, CircleAlert, CircleCheck, Clock } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { api, apiPage, currentUser, type CaseSummary } from '@/api/client'
import type { components } from '@/api/schema'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { HardStop, Kbd, Pill, RecommendationPill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from '@/components/ui/select'
import {
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow,
} from '@/components/ui/table'
import { ago, caseTypeWord, exactTime, FINAL_STATUSES, minutesSince, QUEUE_SLA_MINUTES, usd, waitState, agoPhrase } from '@/lib/format'
import { cn } from '@/lib/utils'

type UnrecognizedCause = components['schemas']['UnrecognizedCause']

type Overview = components['schemas']['CaseOverview']
type Scope = 'queue' | 'all'
type View = 'open' | 'mine' | 'unclaimed' | 'handled'

// Rows per page: the server sends the next page only when asked.
const PAGE = 50

// The start of today in the reviewer's own time zone, for "handled today".
function startOfToday(): string {
  const d = new Date()
  d.setHours(0, 0, 0, 0)
  return d.toISOString()
}

export function QueuePage({ scope }: { scope: Scope }) {
  const user = currentUser()
  const navigate = useNavigate()
  const [view, setView] = useState<View>('open')
  const [caseType, setCaseType] = useState('all')
  const [selected, setSelected] = useState(0)
  // One cause chosen in the grouping above: only its cases are listed.
  const [cause, setCause] = useState<UnrecognizedCause | null>(null)
  const causes = useQuery({
    queryKey: ['unrecognized'],
    queryFn: () => api<{ causes: UnrecognizedCause[] }>('GET', '/unrecognized'),
    enabled: user.role !== 'support',
  })
  const typeParam = caseType === 'all' ? '' : `&case_type=${encodeURIComponent(caseType)}`
  // The counts come from the server, so the cards and tab totals are right however many cases
  // there are; the rows are fetched a page at a time, by cursor.
  const overview = useQuery({
    queryKey: ['cases', 'overview', caseType],
    queryFn: () => api<Overview>('GET', `/cases/overview?today_from=${encodeURIComponent(startOfToday())}${typeParam}`),
  })
  const list = useInfiniteQuery({
    queryKey: ['cases', 'list', view, caseType, cause?.field, cause?.value],
    initialPageParam: '',
    queryFn: ({ pageParam }) => apiPage<CaseSummary[]>('GET', `/cases?view=${view}&limit=${PAGE}${typeParam}`
      + (cause ? `&cause=${encodeURIComponent(`${cause.field}|${cause.value}`)}` : '')
      + (pageParam ? `&after=${encodeURIComponent(pageParam)}` : '')),
    getNextPageParam: (last) => last.next ?? undefined,
  })
  const next = useQuery({
    queryKey: ['cases', 'next-unclaimed'],
    queryFn: () => api<CaseSummary[]>('GET', '/cases?view=unclaimed&status=queued&limit=1'),
    enabled: user.role === 'reviewer',
  })
  const error = list.error ?? overview.error
  const isPending = list.isPending
  const rows = list.data?.pages.flatMap((p) => p.data) ?? []
  const mine = (c: CaseSummary) => c.assignee_id === user.id
  const counts = overview.data
  const total = cause ? cause.cases : counts ? { open: counts.open, mine: counts.mine, unclaimed: counts.unclaimed, handled: counts.handled }[view] : rows.length
  const handledToday = counts ? (scope === 'all' ? counts.handled_today : counts.handled_today_by_me) : 0
  const oldestWait = counts?.oldest_unclaimed ?? undefined

  useEffect(() => {
    setSelected(0)
  }, [view, caseType, cause])

  // Arrow keys move through the table and Enter opens the case, so the queue never needs a mouse.
  const rowsRef = useRef(rows)
  rowsRef.current = rows
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.target instanceof HTMLElement && event.target.closest('input, textarea, [role="dialog"], [role="listbox"]')) return
      if (event.key === 'ArrowDown' || event.key === 'j') setSelected((i) => Math.min(i + 1, rowsRef.current.length - 1))
      else if (event.key === 'ArrowUp' || event.key === 'k') setSelected((i) => Math.max(i - 1, 0))
      else if (event.key === 'Enter' && rowsRef.current[selected]) navigate(`/cases/${rowsRef.current[selected].id}`)
      else return
      event.preventDefault()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [selected, navigate])

  // The select shows each option's label, not its value, so it reads "All case types".
  const typeOptions = [{ value: 'all', label: 'All case types' }, ...(counts?.case_types ?? []).map((t) => ({ value: t, label: caseTypeWord(t) }))]

  return (
    <div className="flex flex-col gap-6">
      <div className="flex items-end justify-between gap-4">
        <div>
          <h1 className="text-3xl font-semibold tracking-tight">{scope === 'queue' ? 'Queue' : 'All cases'}</h1>
          <p className="text-sm text-muted-foreground">
            {scope === 'queue'
              ? 'Longest-waiting first. Claim one to see its evidence and decide.'
              : 'Every case this role can see, open and closed.'}
          </p>
        </div>
        {user.role === 'reviewer' && <ClaimNext next={next.data?.[0]} />}
      </div>

      {error ? <Card><ErrorState error={error} /></Card> : (<>
      <div className="grid grid-cols-3 gap-4">
        <SummaryCard
          label="For you"
          value={counts?.mine ?? 0}
          detail={counts?.mine ? 'Claimed by you and still open' : 'Nothing claimed right now'}
          tone={counts?.mine ? 'attention' : 'neutral'}
          onClick={() => setView('mine')}
        />
        <SummaryCard
          label="Waiting to be claimed"
          value={counts?.unclaimed ?? 0}
          detail={oldestWait ? `Longest wait ${ago(oldestWait)}` : 'The queue is empty'}
          tone="neutral"
          onClick={() => setView('unclaimed')}
        />
        <SummaryCard
          label={scope === 'queue' ? 'Handled by you today' : 'Handled today'}
          value={handledToday}
          detail="Approved, rejected or closed"
          tone={handledToday ? 'success' : 'neutral'}
          onClick={() => setView('handled')}
        />
      </div>

      {scope === 'queue' && <AutomationLine />}

      {causes.data && causes.data.causes.length > 0 && (
        <CausesPanel causes={causes.data.causes} chosen={cause} onChoose={setCause} />
      )}

      <Card className="gap-0 py-0 shadow-sm">
        <div className="flex items-center gap-3 border-b px-5 py-3">
          <div className="flex items-center gap-1" role="tablist" aria-label="Which cases">
            {(['open', 'mine', 'unclaimed', 'handled'] as const).map((v) => (
              <button
                key={v}
                role="tab"
                aria-selected={view === v}
                onClick={() => setView(v)}
                className={cn(
                  'rounded-md px-2.5 py-1 text-sm font-medium focus-visible:outline-2 focus-visible:outline-ring',
                  view === v ? 'bg-brand-soft text-brand-ink' : 'text-muted-foreground hover:bg-muted hover:text-foreground',
                )}
              >
                {{ open: 'All open', mine: 'For you', unclaimed: 'Unclaimed', handled: 'Handled' }[v]}
              </button>
            ))}
          </div>
          <div className="ml-auto flex items-center gap-3">
            <span className="text-xs text-muted-foreground">
              <Kbd>↑</Kbd><Kbd>↓</Kbd> to move, <Kbd>Enter</Kbd> to open
            </span>
            <Select value={caseType} items={typeOptions} onValueChange={(value) => setCaseType(value ?? 'all')}>
              <SelectTrigger size="sm" className="w-44" aria-label="Case type">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {typeOptions.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
        </div>

        {isPending ? <SkeletonRows /> : rows.length === 0 ? (
          <EmptyState title={view === 'mine' ? 'Nothing claimed by you' : 'No cases here'}>
            {view === 'mine' ? 'Claim a case from the queue to start reviewing it.' : 'New cases appear here as they arrive.'}
          </EmptyState>
        ) : (
          <div>
            <Table>
              {/* Sticks to the top of the window while the page scrolls. */}
              <TableHeader className="sticky top-0 z-10 bg-card">
                <TableRow>
                  <TableHead className="w-10 pl-5"><span className="sr-only">State</span></TableHead>
                  <TableHead>Case</TableHead>
                  <TableHead>Customer</TableHead>
                  <TableHead>Why it's here</TableHead>
                  <TableHead className="text-right">Amount</TableHead>
                  <TableHead>Waiting</TableHead>
                  <TableHead className="pr-5">Status</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((c, i) => (
                  <CaseRow key={c.id} c={c} mine={mine(c)} selected={i === selected} onOpen={() => navigate(`/cases/${c.id}`)} onHover={() => setSelected(i)} />
                ))}
              </TableBody>
            </Table>
            <div className="flex items-center justify-between border-t px-5 py-3 text-sm text-muted-foreground">
              <span>Showing {rows.length} of {Math.max(total, rows.length)}</span>
              {list.hasNextPage && (
                <Button variant="outline" size="sm" disabled={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
                  {list.isFetchingNextPage ? 'Loading…' : `Show ${Math.min(PAGE, Math.max(total - rows.length, 1))} more`}
                </Button>
              )}
            </div>
          </div>
        )}
      </Card>
      </>)}
    </div>
  )
}

// The page's one primary action: take the longest-waiting unclaimed case and open it.
function ClaimNext({ next }: { next: CaseSummary | undefined }) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const claim = useMutation({
    mutationFn: (id: string) => api('POST', `/cases/${id}/claim`),
    onSuccess: async (_, id) => {
      await queryClient.invalidateQueries()
      navigate(`/cases/${id}`)
    },
  })
  return (
    <div className="flex flex-col items-end gap-1">
      <Button onClick={() => next && claim.mutate(next.id)} disabled={!next || claim.isPending}>Claim next case</Button>
      {claim.error && <p className="text-xs text-danger-ink" role="alert">{claim.error.message}</p>}
    </div>
  )
}

function SummaryCard({ label, value, detail, tone, onClick }: {
  label: string; value: number; detail: string; tone: 'success' | 'attention' | 'danger' | 'neutral'; onClick: () => void
}) {
  const accent = { success: 'text-success-ink', attention: 'text-attention-ink', danger: 'text-danger-ink', neutral: 'text-foreground' }[tone]
  return (
    <button onClick={onClick} className="rounded-xl border bg-tint p-5 text-left shadow-sm transition-colors hover:bg-brand-soft focus-visible:outline-2 focus-visible:outline-ring">
      <p className="text-sm text-muted-foreground">{label}</p>
      <p className={cn('mt-1 text-3xl font-semibold', accent)}>{value}</p>
      <p className="mt-1 text-xs text-muted-foreground">{detail}</p>
    </button>
  )
}

function CaseRow({ c, mine, selected, onOpen, onHover }: {
  c: CaseSummary; mine: boolean; selected: boolean; onOpen: () => void; onHover: () => void
}) {
  const ref = useRef<HTMLTableRowElement>(null)
  useEffect(() => {
    if (selected) ref.current?.scrollIntoView({ block: 'nearest' })
  }, [selected])
  const finished = FINAL_STATUSES.has(c.status)
  // Only unclaimed, open work is on the clock: once someone has it, the wait is theirs to explain.
  const wait = c.assignee_id === null && !finished ? waitState(c.waiting_since) : 'within'
  const untilSla = Math.max(1, Math.ceil(QUEUE_SLA_MINUTES - minutesSince(c.waiting_since)))
  return (
    <TableRow
      ref={ref}
      onClick={onOpen}
      onMouseEnter={onHover}
      aria-selected={selected}
      className={cn('cursor-pointer border-l-2 border-l-transparent hover:bg-brand-soft/50', selected && 'border-l-brand bg-brand-soft/70')}
    >
      <TableCell className="pl-5">
        {finished ? <CircleCheck className="size-4 text-success" aria-label="Handled" />
          : mine ? <CircleAlert className="size-4 text-attention" aria-label="Needs you" />
            : <Clock className="size-4 text-subtle" aria-label="Waiting" />}
      </TableCell>
      <TableCell>
        <div className="font-medium">{c.external_reference ?? c.id.slice(0, 8)}</div>
        <div className="text-xs text-muted-foreground">{caseTypeWord(c.case_type)}</div>
      </TableCell>
      <TableCell className="text-muted-foreground">{c.customer_id ?? 'Not matched yet'}</TableCell>
      <TableCell className="max-w-sm">
        <div className="flex items-center gap-2">
          <RecommendationPill outcome={c.recommendation} />
          {c.blocks_approval && <HardStop />}
          {c.sar_reasons.length > 0 && <Pill tone="danger" outline>SAR review</Pill>}
        </div>
        <div className="mt-1 truncate text-xs text-muted-foreground" title={c.headline ?? undefined}>
          {c.headline ?? (c.recommendation === 'approve' ? 'Every check passed' : '—')}
        </div>
      </TableCell>
      <TableCell className="text-right font-medium">{usd(c.amount_cents)}</TableCell>
      <TableCell title={exactTime(c.waiting_since)}>
        <span className={cn('text-sm', {
          within: 'text-muted-foreground', near: 'text-foreground',
          overdue: 'font-medium text-attention-ink', stale: 'font-medium text-danger-ink',
        }[wait])}>{ago(c.waiting_since)}</span>
        {wait === 'near' && <div className="text-xs text-muted-foreground">SLA in {untilSla}m</div>}
        {wait === 'overdue' && <div className="text-xs text-attention-ink">Past 2h SLA</div>}
        {wait === 'stale' && <div className="text-xs text-danger-ink">Waiting over a day</div>}
      </TableCell>
      <TableCell className="pr-5">
        <div className="flex flex-col items-start gap-1">
          <StatusPill status={c.status} />
          {mine && !finished && <Pill tone="attention" outline>For you</Pill>}
        </div>
      </TableCell>
    </TableRow>
  )
}

// Whether clean payouts go out on their own. Off by default, so every withdrawal waits for a
// person; the people who can change it (ops, Compliance) see where.
function AutomationLine() {
  const role = currentUser().role
  const allowed = role === 'ops_admin' || role === 'finance_compliance'
  const { data } = useQuery({
    queryKey: ['policies'],
    queryFn: () => api<components['schemas']['PolicyHistory']>('GET', '/policies'),
    enabled: allowed,
  })
  const a = data?.active.autonomy
  if (!allowed || !a) return null
  const on = a.auto_clear && !a.paused
  return (
    <p className="flex items-center gap-2 text-sm text-muted-foreground">
      <CircleCheck className={cn('size-4 shrink-0', on ? 'text-success-ink' : 'text-subtle')} aria-hidden />
      {on
        ? <>Payouts that pass every check are approved automatically, up to {usd(a.auto_clear_max_cents)} each and {usd(a.auto_clear_daily_cents)} a day. Only the rest wait here.</>
        : <>Auto-approval is off: every payout waits here, even one that passes every check.</>}
      <Link to="/settings/rules" className="font-medium text-link hover:underline">{on ? 'Change in Rules' : 'Turn it on in Rules'}</Link>
    </p>
  )
}

// Cases held by an unrecognised value, grouped by cause: one word in one field is investigated
// once, not case by case. It stays one line until opened, so the queue itself leads the page;
// choosing a cause lists only its cases.
function CausesPanel({ causes, chosen, onChoose }: { causes: UnrecognizedCause[]; chosen: UnrecognizedCause | null; onChoose: (c: UnrecognizedCause | null) => void }) {
  const [open, setOpen] = useState(false)
  return (
    <Card className="gap-0 py-0">
      <div className="flex items-center gap-2 px-4 py-2.5">
        <CircleAlert className="size-4 shrink-0 text-attention-ink" aria-hidden />
        <h2 className="text-sm">
          <span className="font-semibold">{causes.length} unrecognised value{causes.length === 1 ? ' is' : 's are'} holding cases</span>
          {chosen
            ? <span className="text-muted-foreground"> · showing <code className="rounded bg-muted px-1">{chosen.value}</code> in {chosen.field}</span>
            : <span className="text-muted-foreground"> · the platform team needs to say what each means</span>}
        </h2>
        <div className="ml-auto flex items-center gap-1">
          {chosen && <Button variant="ghost" size="sm" onClick={() => onChoose(null)}>Show every case</Button>}
          <Button variant="ghost" size="sm" onClick={() => setOpen((o) => !o)} aria-expanded={open}>
            {open ? 'Hide causes' : 'See causes'}
            <ChevronDown className={cn('size-3.5 transition-transform', open && 'rotate-180')} aria-hidden />
          </Button>
        </div>
      </div>
      {open && (
        <ul className="flex flex-col border-t py-1 text-sm">
          {causes.slice(0, 6).map((c) => {
            const active = chosen?.field === c.field && chosen.value === c.value
            return (
              <li key={`${c.field}|${c.value}`} className="flex items-center justify-between gap-3 px-4 py-1.5 hover:bg-muted/60">
                <span className="min-w-0">
                  <code className="rounded bg-muted px-1">{c.value}</code> in {c.field}
                  <span className="text-muted-foreground"> · {c.cases} case{c.cases === 1 ? '' : 's'} · first seen {agoPhrase(c.first_seen)}</span>
                </span>
                <Button variant={active ? 'secondary' : 'ghost'} size="sm" onClick={() => onChoose(active ? null : c)} aria-pressed={active}>
                  {active ? 'Showing these' : 'Show these cases'}
                </Button>
              </li>
            )
          })}
        </ul>
      )}
    </Card>
  )
}
