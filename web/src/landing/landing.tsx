// The public front page, styled as a printed case file: paper, ink, a serif for headlines and one
// vermilion accent for the reviewer's stamp. Static apart from the live scoreboard numbers.
import { ArrowDown, ArrowRight, ArrowUpRight, Check, X } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { site } from './site'

const TUTORIAL = '/app/?tour=1'
const SANDBOX = '/app/'

const solid = 'inline-flex h-11 items-center gap-2 rounded-md bg-ink px-5 text-sm font-medium text-paper transition-colors hover:bg-stamp'
const plain = 'inline-flex h-11 items-center gap-1.5 px-1 text-sm font-medium text-ink underline decoration-rule decoration-2 underline-offset-4 transition-colors hover:decoration-stamp'
const wrap = 'mx-auto max-w-6xl px-6'

export function Landing() {
  return (
    <div className="flex min-h-screen flex-col bg-paper text-ink">
      <Header />
      <main className="flex-1">
        <Hero />
        <Problem />
        <HowItWorks />
        <SystemDesign />
        <Screens />
        <Guarantees />
        <Proof />
        <Stack />
        <Cta />
      </main>
      <Footer />
    </div>
  )
}

function Header() {
  return (
    <header className="sticky top-0 z-10 border-b border-rule bg-paper/90 backdrop-blur">
      <div className={cn(wrap, 'flex h-14 items-center gap-8')}>
        <a href="/" className="flex items-center gap-2.5">
          <span className="flex size-7 items-center justify-center rounded-sm border-2 border-stamp font-display text-sm font-bold text-stamp">P</span>
          <span className="font-display text-lg font-semibold tracking-tight">Payout Review</span>
        </a>
        <nav className="hidden items-center gap-6 font-mono text-xs text-ink-soft md:flex" aria-label="Sections">
          <a href="#problem" className="hover:text-ink">problem</a>
          <a href="#how" className="hover:text-ink">flow</a>
          <a href="#design" className="hover:text-ink">design</a>
          <a href="#guarantees" className="hover:text-ink">guarantees</a>
          <a href="#stack" className="hover:text-ink">stack</a>
        </nav>
        <a href={SANDBOX} className="ml-auto inline-flex h-9 items-center gap-1.5 rounded-md border border-ink px-3 text-sm font-medium hover:bg-ink hover:text-paper">
          <span className="hidden sm:inline">Open the</span> sandbox <ArrowUpRight className="size-3.5" aria-hidden />
        </a>
      </div>
    </header>
  )
}

function Hero() {
  return (
    <section className="border-b border-rule">
      <div className={cn(wrap, 'grid gap-14 pt-16 pb-16 md:pt-24 lg:grid-cols-12 lg:items-center')}>
        <div className="lg:col-span-7">
          <p className="font-mono text-xs tracking-widest text-ink-soft uppercase">File 001 · a technical demo</p>
          <h1 className="mt-6 font-display text-5xl leading-none font-semibold tracking-tight text-balance md:text-7xl">
            Every payout investigated before anyone pays&nbsp;it.
          </h1>
          <p className="mt-8 max-w-xl text-lg text-pretty text-ink-soft">
            I used to work risk at a sports betting exchange. Signing off one withdrawal meant five open tabs, a rulebook
            that mostly lived in a senior analyst's head, and hoping no chargeback showed up after the money was gone.
            This is the review desk I wish we'd had.
          </p>
          <div className="mt-10 flex flex-wrap items-center gap-x-6 gap-y-3">
            <a href={TUTORIAL} className={solid}>Play the 5-minute tutorial <ArrowRight className="size-4" aria-hidden /></a>
            <a href={SANDBOX} className={plain}>or just poke around the sandbox</a>
          </div>
          <p className="mt-6 font-mono text-xs text-ink-soft">No sign-up · synthetic data, real API · best on a laptop</p>
        </div>
        <div className="lg:col-span-5">
          <CaseSlip />
        </div>
      </div>
      <figure className={cn(wrap, 'pb-20')}>
        <div className="overflow-hidden rounded-md border border-ink bg-card shadow-2xl shadow-ink/15">
          <img src="/app/landing/case.jpg" width={1440} height={900} alt="A withdrawal case in the review desk: the recommendation, each failing check with its reason and procedure, and the decision panel with approval blocked by a hard stop." className="w-full" />
        </div>
        <figcaption className="mt-3 font-mono text-xs text-ink-soft">
          Fig. 1. A held withdrawal in the sandbox. Approve stays locked while a hard stop is open.
        </figcaption>
      </figure>
    </section>
  )
}

const SLIP: { ok: boolean; text: string }[] = [
  { ok: true, text: 'Balance reconciles with the ledger' },
  { ok: true, text: 'Deposits cover the amount' },
  { ok: false, text: 'Card shared with 2 other accounts' },
  { ok: false, text: 'Deposit charged back 9 days ago' },
]

// A paper slip of one case, so the idea reads before anyone scrolls to a screenshot.
function CaseSlip() {
  return (
    <div className="relative mx-auto max-w-md" aria-hidden>
      <div className="absolute inset-0 translate-x-3 translate-y-3 rotate-2 rounded-sm border border-rule bg-paper-deep" />
      <div className="bg-ledger relative -rotate-1 rounded-sm border border-ink bg-card px-6 pt-5 pb-7 font-mono text-sm">
        <div className="flex justify-between text-xs text-ink-soft"><span>WITHDRAWAL</span><span>WD-40219</span></div>
        <p className="mt-4 font-display text-4xl font-semibold tracking-tight">$4,250.00</p>
        <p className="mt-1 text-xs text-ink-soft">customer c_8f21 · account opened 41 days ago</p>
        <ul className="mt-6 flex flex-col gap-2">
          {SLIP.map((l) => (
            <li key={l.text} className="flex items-center gap-2.5">
              {l.ok
                ? <Check className="size-4 shrink-0 text-success-ink" />
                : <X className="size-4 shrink-0 text-stamp" />}
              <span className={l.ok ? 'text-ink-soft' : 'text-ink'}>{l.text}</span>
            </li>
          ))}
        </ul>
        <div className="mt-6 border-t border-dashed border-ink pt-3 text-xs text-ink-soft">
          reviewer: <span className="text-ink">R. One</span> · procedure v3 shown
        </div>
        <span className="absolute right-4 bottom-3 -rotate-12 bg-card rounded-sm border-2 border-stamp px-3 py-1 text-lg font-bold tracking-widest text-stamp uppercase">
          Held
        </span>
      </div>
    </div>
  )
}

// Section heading in two columns: a numbered label on the left, the headline beside it.
function Section({ id, n, label, title, intro, children, className }: {
  id?: string; n: string; label: string; title: ReactNode; intro?: ReactNode; children: ReactNode; className?: string
}) {
  return (
    <section id={id} className={cn('scroll-mt-14 border-b border-rule', className)}>
      <div className={cn(wrap, 'py-20 md:py-24')}>
        <div className="grid gap-4 md:grid-cols-12">
          <p className="font-mono text-xs tracking-widest text-stamp uppercase md:col-span-3 md:pt-3">{n} / {label}</p>
          <div className="md:col-span-9">
            <h2 className="font-display text-4xl leading-tight font-semibold tracking-tight text-balance md:text-5xl">{title}</h2>
            {intro && <p className="mt-5 max-w-2xl text-lg text-pretty text-ink-soft">{intro}</p>}
          </div>
        </div>
        <div className="mt-14">{children}</div>
      </div>
    </section>
  )
}

const PAINS = [
  { title: 'Evidence in five places', body: 'Balance, deposits, bets, linked accounts, alerts and restrictions each had their own tool. Every payout meant opening all of them and copying numbers across.' },
  { title: 'Rules nobody wrote down', body: 'New reviewers learned by sitting next to the risk lead. When the lead was busy, people guessed, and two of us could call the same case differently.' },
  { title: 'Mistakes found late', body: 'A chargeback would land days after the payout went out. When someone asked who approved it and why, the answer was scattered across all five systems.' },
]

const BEFORE = ['wallet admin', 'payments portal', 'alerts channel', 'restrictions spreadsheet', '"is this ok?" threads']
const AFTER = [
  'the customer\'s full history, already gathered',
  'each failed check, explained',
  'the written procedure for that reason',
  'how similar cases went',
  'approve, hold or reject, with a note',
  'an audit trail nobody can edit',
]

function Problem() {
  return (
    <Section id="problem" n="01" label="The problem" title="What the job actually looked like"
      intro="Every withdrawal needed a person to sign off. Most of that person's time went on collecting evidence, not judging it.">
      <ol className="grid gap-10 md:grid-cols-3">
        {PAINS.map((p, i) => (
          <li key={p.title} className="border-t-2 border-ink pt-5">
            <p className="font-mono text-xs text-ink-soft">{String(i + 1).padStart(2, '0')}</p>
            <h3 className="mt-2 font-display text-2xl font-semibold tracking-tight">{p.title}</h3>
            <p className="mt-3 text-ink-soft">{p.body}</p>
          </li>
        ))}
      </ol>

      <div className="mt-16 grid gap-8 rounded-sm border border-ink bg-card p-6 md:grid-cols-2 md:p-10">
        <div>
          <p className="font-mono text-xs tracking-widest text-ink-soft uppercase">Before · per payout</p>
          <ul className="mt-5 flex flex-col gap-3 font-mono text-sm text-ink-soft">
            {BEFORE.map((t) => <li key={t} className="line-through decoration-stamp decoration-2">{t}</li>)}
          </ul>
        </div>
        <div className="border-t border-dashed border-ink pt-8 md:border-t-0 md:border-l md:pt-0 md:pl-10">
          <p className="font-mono text-xs tracking-widest text-stamp uppercase">After · one case</p>
          <ul className="mt-5 flex flex-col gap-3">
            {AFTER.map((t) => (
              <li key={t} className="flex items-start gap-2.5"><Check className="mt-1 size-4 shrink-0 text-stamp" aria-hidden />{t}</li>
            ))}
          </ul>
        </div>
      </div>
    </Section>
  )
}

const FLOW = [
  { title: 'Ingest', body: 'The operator sends each customer\'s account, deposits, bets, ledger and payment methods through one idempotent API, so retries never double up.' },
  { title: 'Investigate', body: 'When a withdrawal arrives, about a dozen deterministic checks run: balance integrity, source of funds, shared cards and devices, velocity, bonus wagering, chargebacks, alerts.' },
  { title: 'Decide', body: 'A reviewer claims the case and sees the recommendation, the procedure for each reason and similar past cases. Hard stops can\'t be approved, whatever the note says.' },
  { title: 'Prove', body: 'Each step goes into an append-only audit trail. A payout only counts as paid once the provider\'s signed callback says so.' },
]

function HowItWorks() {
  return (
    <Section id="how" n="02" label="The flow" title="From withdrawal to decision"
      intro="The rules decide what's safe, the software does the legwork, and a person makes the call.">
      <ol className="grid gap-10 md:grid-cols-2 lg:grid-cols-4 lg:gap-8">
        {FLOW.map((s, i) => (
          <li key={s.title} className="relative">
            <div className="flex items-center gap-3">
              <span className="flex size-9 items-center justify-center rounded-full border-2 border-ink font-mono text-sm font-semibold">{i + 1}</span>
              <span className="h-px flex-1 bg-rule" aria-hidden />
            </div>
            <h3 className="mt-5 font-display text-2xl font-semibold tracking-tight">{s.title}</h3>
            <p className="mt-3 text-sm text-ink-soft">{s.body}</p>
          </li>
        ))}
      </ol>
      <p className="mt-14 max-w-3xl border-l-2 border-stamp pl-5 text-ink-soft">
        <span className="font-medium text-ink">The rest of the back office runs on the same case model.</span> Chargeback
        and decline matching, alert triage, account restrictions (approved by a person), document requests, trade reviews,
        versioned rules and procedures, a CSV backtest, AI-drafted summaries and role-based views.
      </p>
    </Section>
  )
}

type Node = { title: string; body: string }

const OUTSIDE: Node[] = [
  { title: 'Operator platform', body: 'Customers, wallet, ledger, bets. Sends snapshots and withdrawals.' },
  { title: 'Payment processors', body: 'Signed payout callbacks, chargeback and decline reports.' },
  { title: 'Alert sources', body: 'Signed webhooks and a Slack channel.' },
  { title: 'KYC vendor, helpdesk', body: 'Document checks; customer replies.' },
  { title: 'Operator admin', body: 'Restrictions written back only after approval.' },
]

const CORE: Node[] = [
  { title: 'Intake', body: 'Idempotent ingest, HMAC-verified webhooks, processor report matching.' },
  { title: 'Investigation', body: 'Deterministic checks under a versioned rule set; unknown values fail closed.' },
  { title: 'Case model', body: 'Seven case types, each a state machine the database also enforces.' },
  { title: 'Review desk', body: 'React app served by the same binary; roles enforced by the API.' },
  { title: 'Workers', body: 'Write-backs, document sync, Slack outcomes, audit export, hourly reconcile.' },
  { title: 'Agent', body: 'Claude drafts summaries and replies from cited records. No decision rights.' },
]

const PEOPLE: Node[] = [
  { title: 'Reviewers', body: 'Claim, read, decide.' },
  { title: 'Ops admins', body: 'Rules, procedures, backtests.' },
  { title: 'Compliance', body: 'Audit and approve actions.' },
  { title: 'Support', body: 'Status, never evidence.' },
]

function NodeBox({ node }: { node: Node }) {
  return (
    <li className="rounded-sm border border-rule bg-card px-3.5 py-3">
      <p className="text-sm font-semibold">{node.title}</p>
      <p className="mt-0.5 text-xs text-ink-soft">{node.body}</p>
    </li>
  )
}

// A connector between columns: down on narrow screens, across on wide ones, with what crosses it.
function Flow({ label }: { label: string }) {
  return (
    <div className="flex shrink-0 flex-row items-center justify-center gap-2 xl:w-20 xl:flex-col" aria-hidden>
      <ArrowRight className="size-5 rotate-90 text-stamp xl:rotate-0" />
      <span className="text-center font-mono text-xs text-ink-soft">{label}</span>
    </div>
  )
}

function ColumnLabel({ children }: { children: ReactNode }) {
  return <p className="font-mono text-xs tracking-widest text-ink-soft uppercase">{children}</p>
}

function SystemDesign() {
  return (
    <Section id="design" n="03" label="System design" title="One service in the middle"
      className="bg-paper-deep"
      intro="Every outside system sits behind an adapter with a simulator, which is why the sandbox runs end to end on made-up data. A real connector would slot in behind the same interface. There's no code in here that can send money.">
      <figure aria-label="System design: outside systems feed one Go service backed by PostgreSQL, which the review team uses through role-based screens.">
        <div className="flex flex-col gap-3 xl:flex-row xl:items-stretch">
          <div className="flex flex-col gap-2 xl:w-56">
            <ColumnLabel>Outside systems</ColumnLabel>
            <ul className="grid flex-1 gap-2 sm:grid-cols-2 lg:grid-cols-5 xl:flex xl:flex-col">{OUTSIDE.map((n) => <NodeBox key={n.title} node={n} />)}</ul>
          </div>

          <Flow label="signed, idempotent" />

          <div className="flex flex-1 flex-col gap-3">
            <div className="flex flex-1 flex-col gap-3 rounded-sm border-2 border-ink bg-paper p-4">
              <div className="flex flex-wrap items-baseline justify-between gap-2">
                <p className="font-mono text-xs tracking-widest text-stamp uppercase">Payout Review · one Go binary</p>
                <p className="font-mono text-xs text-ink-soft">REST + OpenAPI</p>
              </div>
              <ul className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-2">{CORE.map((n) => <NodeBox key={n.title} node={n} />)}</ul>
            </div>
            <ArrowDown className="mx-auto size-5 text-stamp" aria-hidden />
            <div className="rounded-sm border-2 border-ink bg-ink p-4 text-paper">
              <p className="font-mono text-xs tracking-widest uppercase">PostgreSQL</p>
              <p className="mt-1.5 text-sm text-paper/80">
                The second line of defence. Triggers enforce each state machine and refuse edits to history, and the app
                connects as a role with no UPDATE or DELETE on it. Audit events export hash-chained to write-once storage.
              </p>
            </div>
          </div>

          <Flow label="role-based API" />

          <div className="flex flex-col gap-2 xl:w-44">
            <ColumnLabel>People</ColumnLabel>
            <ul className="grid flex-1 gap-2 sm:grid-cols-2 lg:grid-cols-4 xl:flex xl:flex-col">{PEOPLE.map((n) => <NodeBox key={n.title} node={n} />)}</ul>
          </div>
        </div>

        <div className="mt-6 rounded-sm border border-dashed border-ink px-4 py-3.5">
          <p className="text-sm font-semibold">Off to the side: a synthetic generator and eval, in Python</p>
          <p className="mt-0.5 text-sm text-ink-soft">
            It invents customers with planted problems, sends them in through the public API like an operator would, then
            grades the service's answers against labels the service never sees.
          </p>
        </div>
      </figure>
    </Section>
  )
}

const SHOTS = [
  { src: '/app/landing/audit.jpg', title: 'The audit trail', body: 'Who did what, when, and which procedure version was on screen.' },
  { src: '/app/landing/backtest.jpg', title: 'Backtest', body: 'Drop in last month\'s payouts as a CSV and see what the rules would have held.' },
  { src: '/app/landing/agent.jpg', title: 'The agent\'s draft', body: 'A summary and customer reply where every claim cites its record. It can\'t decide anything.' },
]

function Screens() {
  return (
    <Section n="04" label="Screens" title="A few more pages from the sandbox">
      <div className="grid gap-10 md:grid-cols-3 md:gap-6">
        {SHOTS.map((s, i) => (
          <figure key={s.title}>
            <div className="overflow-hidden rounded-sm border border-ink bg-card">
              <img src={s.src} width={1440} height={900} alt={`${s.title}: ${s.body}`} className="w-full" />
            </div>
            <figcaption className="mt-4">
              <p className="font-mono text-xs text-ink-soft">Fig. {i + 2}</p>
              <p className="mt-1 font-display text-xl font-semibold tracking-tight">{s.title}</p>
              <p className="mt-1 text-sm text-ink-soft">{s.body}</p>
            </figcaption>
          </figure>
        ))}
      </div>
    </Section>
  )
}

const GUARANTEES = [
  { title: 'It never moves money', how: 'There\'s no payout-sending code at all. "Approved" hands off to the operator; "paid" needs the provider\'s signed confirmation.' },
  { title: 'A person makes every call', how: 'Database triggers refuse any decision that didn\'t come from the case\'s assigned reviewer, citing its own recommendation.' },
  { title: 'Hard stops stay stopped', how: 'The checks run again inside the decision\'s transaction, so a balance that doesn\'t add up blocks approval no matter what.' },
  { title: 'History is write-once', how: 'The app\'s database login has no UPDATE or DELETE on history tables, and triggers refuse it too.' },
  { title: 'The AI only drafts', how: 'The agent\'s role can\'t decide, approve or send. Any claim without a cited record gets dropped before it\'s shown.' },
  { title: 'Unknown means stop', how: 'A status the service doesn\'t recognise becomes a hard stop, grouped by cause so the platform team can define it.' },
]

function Guarantees() {
  return (
    <Section id="guarantees" n="05" label="Guarantees" title="Things it won't let anyone do"
      intro="Each one is checked in code, and by the database wherever that's possible. I broke every rule on purpose to make sure a test notices.">
      <ol className="border-t border-ink">
        {GUARANTEES.map((g, i) => (
          <li key={g.title} className="grid gap-2 border-b border-rule py-6 md:grid-cols-12 md:gap-6">
            <span className="font-mono text-sm text-stamp md:col-span-1">{String(i + 1).padStart(2, '0')}</span>
            <h3 className="font-display text-2xl font-semibold tracking-tight md:col-span-4">{g.title}</h3>
            <p className="text-ink-soft md:col-span-7 md:pt-1">{g.how}</p>
          </li>
        ))}
      </ol>
    </Section>
  )
}

type Scoreboard = { summary: { withdrawals: number; false_approvals: number; exact_matches: number } }

function Proof() {
  // The latest random batch from the hosted generator; the section still stands if it's unreachable.
  const [live, setLive] = useState<Scoreboard['summary'] | null>(null)
  useEffect(() => {
    fetch('/demo/eval.json').then((r) => (r.ok ? r.json() : null)).then((d: Scoreboard | null) => d?.summary && setLive(d.summary)).catch(() => undefined)
  }, [])
  const stats = [
    { value: live ? String(live.false_approvals) : '0', label: live ? `false approvals in the latest random batch of ${live.withdrawals}` : 'false approvals across every eval batch' },
    { value: live ? `${live.exact_matches}/${live.withdrawals}` : '100%', label: 'exact matches on outcome and every reason' },
    { value: '229', label: 'deliberate breaks to the rules, each caught by a test' },
    { value: '247', label: 'Go tests, run against a real Postgres' },
  ]
  return (
    <Section n="06" label="Testing" title="How do I know it's right?"
      intro="A separate generator makes up customers with planted problems (a charged-back deposit, a shared device, a bonus not yet wagered) and writes down the right answer. The service never sees those labels. A scoreboard compares the two.">
      <dl className="grid gap-x-8 border-t border-ink sm:grid-cols-2 lg:grid-cols-4">
        {stats.map((s) => (
          <div key={s.label} className="flex flex-col-reverse gap-2 border-b border-rule py-8">
            <dt className="text-sm text-ink-soft">{s.label}</dt>
            <dd className="font-display text-6xl font-semibold tracking-tight">{s.value}</dd>
          </div>
        ))}
      </dl>
      <p className="mt-6 font-mono text-xs text-ink-soft">
        Caveat: synthetic data shows the workflow and guarantees hold. It doesn't show the rules fit any real operator.
      </p>
    </Section>
  )
}

const STACK: { title: string; items: string[] }[] = [
  { title: 'Backend', items: ['Go 1.26, net/http', 'PostgreSQL, sqlc, pgx', 'goose migrations, triggers as guards', 'OpenAPI contract, HMAC webhooks'] },
  { title: 'Frontend', items: ['React 19, TypeScript', 'Tailwind v4, shadcn/ui', 'TanStack Query', 'Types generated from the contract'] },
  { title: 'Quality', items: ['Mutation testing of every rule', 'Playwright screenshots, axe', 'Design-token lint', 'Secret scanning in CI'] },
  { title: 'Data, AI, infra', items: ['Python generator and eval', 'Claude agent, template fallback', 'Fly.io, Docker Compose', 'GitHub Actions'] },
]

function Stack() {
  return (
    <Section id="stack" n="07" label="Stack" title="What it's built with">
      <div className="grid gap-10 sm:grid-cols-2 lg:grid-cols-4">
        {STACK.map((g) => (
          <div key={g.title}>
            <h3 className="border-b border-ink pb-2 font-mono text-xs tracking-widest uppercase">{g.title}</h3>
            <ul className="mt-4 flex flex-col gap-2 text-sm text-ink-soft">
              {g.items.map((i) => <li key={i}>{i}</li>)}
            </ul>
          </div>
        ))}
      </div>
      <p className="mt-12 text-sm text-ink-soft">
        The whole API is in the{' '}
        <a href="/openapi.yaml" target="_blank" rel="noreferrer" className="font-medium text-ink underline decoration-stamp underline-offset-4">OpenAPI contract</a>.
      </p>
    </Section>
  )
}

function Cta() {
  return (
    <section className="bg-ink text-paper">
      <div className={cn(wrap, 'grid gap-10 py-20 md:grid-cols-12 md:items-end md:py-24')}>
        <div className="md:col-span-8">
          <p className="font-mono text-xs tracking-widest uppercase">Your turn</p>
          <h2 className="mt-4 font-display text-4xl leading-tight font-semibold tracking-tight text-balance md:text-6xl">
            Try deciding a payout yourself.
          </h2>
          <p className="mt-5 max-w-xl text-pretty text-paper/75">
            The tutorial gives you one case that must not pay and one that should, then walks through the audit trail,
            the other roles and the back office. Takes about five minutes.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-x-6 gap-y-3 md:col-span-4 md:justify-end">
          <a href={TUTORIAL} className="inline-flex h-11 items-center gap-2 rounded-md bg-stamp px-5 text-sm font-medium text-paper transition-colors hover:bg-paper hover:text-ink">
            Play the tutorial <ArrowRight className="size-4" aria-hidden />
          </a>
          <a href={SANDBOX} className="text-sm font-medium underline decoration-paper/40 decoration-2 underline-offset-4 hover:decoration-paper">Explore on my own</a>
        </div>
      </div>
    </section>
  )
}

function Footer() {
  return (
    <footer className="bg-ink text-paper/70">
      <div className={cn(wrap, 'flex flex-wrap items-center gap-x-6 gap-y-2 border-t border-paper/20 py-6 font-mono text-xs')}>
        <p>{site.author ? `Built by ${site.author}. ` : ''}A technical demo on synthetic data. Not affiliated with any operator.</p>
        {site.links.length > 0 && (
          <ul className="ml-auto flex gap-4">
            {site.links.map((l) => <li key={l.href}><a href={l.href} className="hover:text-paper">{l.label}</a></li>)}
          </ul>
        )}
      </div>
    </footer>
  )
}
