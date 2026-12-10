// The guided tutorial: a bar above each page in the demo that walks a visitor through one payout
// that must not go out, one that should, and the roles and back office around them. It finds its
// own cases from the live queue and ticks steps off as the visitor does them.
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, ArrowRight, Check, GraduationCap, X } from 'lucide-react'
import { useEffect, useState, useSyncExternalStore, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { api, currentUser, isDemo, switchUser, type CaseDetail, type CaseSummary } from '@/api/client'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

type TourState = { open: boolean; step: number; hard?: string; clean?: string; seen: boolean }

const KEY = 'payout-review.tour'
const listeners = new Set<() => void>()
let state: TourState = load()

function load(): TourState {
  try {
    const raw = localStorage.getItem(KEY)
    if (raw) return JSON.parse(raw) as TourState
  } catch { /* A broken saved state starts the tour fresh. */ }
  return { open: false, step: 0, seen: false }
}

function set(next: Partial<TourState>) {
  state = { ...state, ...next }
  localStorage.setItem(KEY, JSON.stringify(state))
  listeners.forEach((l) => l())
}

export function useTour(): TourState {
  return useSyncExternalStore((l) => { listeners.add(l); return () => listeners.delete(l) }, () => state)
}

export const openTour = () => set({ open: true, seen: true })

// Arriving from the landing page's "Play the tutorial" (?tour=1) starts over; a first visit opens it.
export function startTourFromUrl() {
  if (!isDemo()) return
  const params = new URLSearchParams(window.location.search)
  if (params.has('tour')) {
    set({ open: true, step: 0, hard: undefined, clean: undefined, seen: true })
    params.delete('tour')
    const rest = params.toString()
    window.history.replaceState(null, '', window.location.pathname + (rest ? `?${rest}` : ''))
  } else if (!state.seen) {
    set({ open: true, seen: true })
  }
}

type Kind = 'hard' | 'clean'

// An unclaimed withdrawal waiting in the queue: one with a hard stop, or one where every check passed.
async function findCase(kind: Kind): Promise<string | null> {
  const rows = await api<CaseSummary[]>('GET', '/cases?view=unclaimed&status=queued&case_type=withdrawal&limit=100')
  const pick = rows.find((r) => kind === 'hard' ? r.blocks_approval : r.recommendation === 'approve' && !r.blocks_approval)
  return pick?.id ?? null
}

type Step = {
  title: string
  body: ReactNode
  // The case this step watches, and what counts as done; the tour moves on by itself when it is.
  watch?: Kind
  done?: (detail: CaseDetail, me: string) => boolean
}

const STEPS: Step[] = [
  {
    title: 'Welcome to the review desk',
    body: <>Withdrawals at a betting operator, investigated before anyone pays them. You're <b>Reviewer 1</b>. Everything here is synthetic data on the real API, shared with other visitors, so cases move on their own. About five minutes.</>,
  },
  {
    title: 'The queue',
    body: <>Every row is a withdrawal the service has already investigated. <b>Why it's here</b> is the top reason in plain words. <b>Blocks approval</b> marks a hard stop: something no reviewer can approve past.</>,
  },
  {
    title: 'Claim the case',
    body: <>This payout has a hard stop. Its evidence stays hidden until the case is yours, so two reviewers never work the same payout. Press <b>Claim case</b>, or the <b>C</b> key.</>,
    watch: 'hard',
    done: (d, me) => d.case.assignee_id === me,
  },
  {
    title: 'Read why it was flagged',
    body: <>Each check that didn't pass says why, with the record behind it (open <b>The data behind this</b>). Under it is the <b>procedure</b>: what to verify, where to look, when to escalate. That's the training a risk lead used to give each new reviewer by hand, written down and versioned.</>,
  },
  {
    title: 'Try to approve it',
    body: <><b>Approve</b> is locked, and the panel names the hard stop. It isn't only the button: the API re-runs the checks inside the decision, and the database refuses an approval it can't trace to a reviewer. Write a note, then press <b>Reject</b> (or <b>Hold</b>).</>,
    watch: 'hard',
    done: (d) => d.withdrawal?.decision != null || d.case.status === 'on_hold',
  },
  {
    title: 'Read the audit trail',
    body: <>Every step, who took it, and which procedure version they were shown. History is append-only: the app's database login has no permission to edit or delete it, and triggers refuse it as well.</>,
  },
  {
    title: 'A clean case still needs you',
    body: <>Every check passed on this one, yet nothing pays until a person approves it. Claim it, then press <b>Approve</b>. Even then it only becomes <b>paid</b> when the payment provider confirms it.</>,
    watch: 'clean',
    done: (d) => d.withdrawal?.decision != null,
  },
  {
    title: 'Same case, different roles',
    body: <><b>Support</b> sees the status they need to answer a customer, not the evidence. <b>Compliance</b> reads every audit trail and decides nothing. Each role's limits are enforced by the API, not hidden by the screen.</>,
  },
  {
    title: 'Run the back office',
    body: <>As an <b>ops admin</b>: tune rule thresholds (every version kept and cited), write procedures, triage alerts and chargebacks, and <b>backtest</b> the rules against a CSV of past payouts. An agent drafts summaries and customer replies, and can never decide.</>,
  },
  {
    title: 'How do you know it\'s right?',
    body: <>A separate generator invents customers with planted problems and labels the right answer. The service never sees the labels. The demo console compares the two: zero false approvals is the bar. Press <b>Load new data</b> there to see it isn't staged.</>,
  },
]

export function TourBar() {
  const tour = useTour()
  const navigate = useNavigate()
  const location = useLocation()
  const queryClient = useQueryClient()
  const [busy, setBusy] = useState(false)
  const [missing, setMissing] = useState<Kind | null>(null)
  const me = currentUser().id
  const step = STEPS[tour.step] ?? STEPS[0]
  const watched = step.watch ? tour[step.watch] : undefined

  // The same query the case page uses, so a claim or decision there shows here at once.
  const { data } = useQuery({
    queryKey: ['case', watched],
    queryFn: () => api<CaseDetail>('GET', `/cases/${watched}`),
    enabled: tour.open && !!watched,
    refetchInterval: 4000,
  })
  useEffect(() => {
    if (tour.open && data && step.done?.(data, me)) set({ step: tour.step + 1 })
  }, [tour.open, tour.step, data, me, step])

  if (!isDemo() || !tour.open) return null

  const as = (user: string) => {
    if (currentUser().id !== user) {
      switchUser(user)
      queryClient.clear()
    }
  }
  const go = (user: string, path: string) => {
    as(user)
    navigate(path)
  }
  const open = async (kind: Kind, next?: number) => {
    setBusy(true)
    setMissing(null)
    as('reviewer-1')
    try {
      const id = await findCase(kind)
      if (!id) return setMissing(kind)
      set({ [kind]: id, ...(next !== undefined ? { step: next } : {}) })
      navigate(`/cases/${id}`)
    } finally {
      setBusy(false)
    }
  }
  const at = (id?: string, suffix = '') => !!id && location.pathname === `/cases/${id}${suffix}`
  const last = tour.step === STEPS.length - 1
  const finish = () => {
    as('reviewer-1')
    set({ open: false, step: 0 })
    navigate('/')
  }

  // What each step offers to do for the visitor, so nobody has to hunt for the right screen.
  const actions: ReactNode = (() => {
    switch (tour.step) {
      case 0: return <Button size="sm" onClick={() => { go('reviewer-1', '/'); set({ step: 1 }) }}>Start</Button>
      case 1: return <Button size="sm" disabled={busy} onClick={() => void open('hard', 2)}>Find me a case that must not pay</Button>
      case 2: case 3: case 4:
        return tour.hard && !at(tour.hard)
          ? <Button size="sm" variant="outline" onClick={() => go('reviewer-1', `/cases/${tour.hard}`)}>Back to the case</Button>
          : !tour.hard ? <Button size="sm" disabled={busy} onClick={() => void open('hard')}>Find me a case that must not pay</Button> : null
      case 5:
        return tour.hard && !at(tour.hard, '/audit')
          ? <Button size="sm" onClick={() => go('reviewer-1', `/cases/${tour.hard}/audit`)}>Open the audit trail</Button> : null
      case 6:
        return tour.clean && at(tour.clean) ? null
          : tour.clean ? <Button size="sm" variant="outline" onClick={() => go('reviewer-1', `/cases/${tour.clean}`)}>Back to the clean case</Button>
            : <Button size="sm" disabled={busy} onClick={() => void open('clean')}>Find me a clean case</Button>
      case 7: {
        const subject = tour.clean ?? tour.hard
        return (
          <>
            <Button size="sm" variant="outline" onClick={() => go('support-agent', subject ? `/cases/${subject}` : '/')}>View as Support</Button>
            <Button size="sm" variant="outline" onClick={() => go('compliance-analyst', tour.hard ? `/cases/${tour.hard}/audit` : '/all')}>View as Compliance</Button>
          </>
        )
      }
      case 8:
        return (
          <>
            <Button size="sm" variant="outline" onClick={() => go('ops-admin', '/settings/rules')}>Rules</Button>
            <Button size="sm" variant="outline" onClick={() => go('ops-admin', '/settings/procedures')}>Procedures</Button>
            <Button size="sm" variant="outline" onClick={() => go('ops-admin', '/backtest')}>Backtest</Button>
            <Button size="sm" variant="outline" onClick={() => go('ops-admin', '/agent')}>Agent</Button>
          </>
        )
      case 9: return <Button size="sm" variant="outline" render={<a href="/demo/" target="_blank" rel="noreferrer" />}>Open the demo console</Button>
      default: return null
    }
  })()

  return (
    <section aria-label="Tutorial" className="mb-5 rounded-xl border border-brand/25 bg-tint p-4 shadow-sm print:hidden">
      <div className="flex items-start gap-3">
        <div className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-brand-soft text-brand-ink">
          <GraduationCap className="size-4" aria-hidden />
        </div>
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <p className="text-xs font-medium text-brand-ink">Tutorial · step {tour.step + 1} of {STEPS.length}</p>
          <h2 className="text-base font-semibold">{step.title}</h2>
          <p className="max-w-4xl text-sm text-muted-foreground">{step.body}</p>
          {missing && (
            <p className="text-sm text-attention-ink" role="status">
              No {missing === 'hard' ? 'case with a hard stop' : 'clean case'} is waiting right now. Open the{' '}
              <a href="/demo/" target="_blank" rel="noreferrer" className="font-medium underline">demo console</a> and press Load new data, then try again.
            </p>
          )}
        </div>
        <Button variant="ghost" size="icon-sm" onClick={() => set({ open: false })} aria-label="Close the tutorial">
          <X aria-hidden />
        </Button>
      </div>
      <div className="mt-3 flex flex-wrap items-center gap-2 pl-11">
        {actions}
        {step.done && data && step.done(data, me) && <span className="flex items-center gap-1 text-sm text-success-ink"><Check className="size-4" aria-hidden />Done</span>}
        <div className="ml-auto flex items-center gap-3">
          <ol className="hidden items-center gap-1 md:flex" aria-hidden>
            {STEPS.map((_, i) => <li key={i} className={cn('h-1.5 w-4 rounded-full', i <= tour.step ? 'bg-brand' : 'bg-border')} />)}
          </ol>
          <Button size="sm" variant="ghost" disabled={tour.step === 0} onClick={() => set({ step: tour.step - 1 })}>
            <ArrowLeft aria-hidden /> Back
          </Button>
          {last
            ? <Button size="sm" onClick={finish}>Finish</Button>
            : <Button size="sm" variant={step.watch ? 'ghost' : 'outline'} onClick={() => set({ step: tour.step + 1 })}>
                {step.watch ? 'Skip' : 'Next'} <ArrowRight aria-hidden />
              </Button>}
        </div>
      </div>
    </section>
  )
}
