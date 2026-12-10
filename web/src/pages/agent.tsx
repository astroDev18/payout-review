// The agent's month, for ops: what it cost against the cap, how its runs ended, what was hidden,
// and analyst time from opening to decision with and without a suggestion ready.
import { useQuery } from '@tanstack/react-query'
import { api } from '@/api/client'
import { ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { Card } from '@/components/ui/card'
import { FALLBACK_WORDS, usdFromMicro, type AgentMetrics } from '@/lib/agent'
import { caseTypeWord } from '@/lib/format'

const minutes = (m: number | null | undefined) => (m == null ? '—' : m < 1 ? 'under 1 min' : m < 60 ? `${Math.round(m)} min` : `${(m / 60).toFixed(1)} h`)

export function AgentPage() {
  const { data, error, isPending } = useQuery({ queryKey: ['agent-metrics'], queryFn: () => api<AgentMetrics>('GET', '/agent/metrics') })
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Agent</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Drafts a summary and next step on held cases, citing evidence. It never decides, pays or sends.
        </p>
      </div>
      {isPending ? <Card><SkeletonRows rows={4} /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <>
          {/* The same card as the queue's counts: a label, one number, a line of context. */}
          <div className="grid grid-cols-3 gap-4">
            <Stat label="This month's spend" value={usdFromMicro(data.spent_microusd)} detail={`of a ${usdFromMicro(data.budget_microusd)} cap · model ${data.model}`}>
              {data.over_budget && <span><Pill tone="attention">Cap reached: template summaries until next month</Pill></span>}
            </Stat>
            <Stat label="Decided with a suggestion ready" value={minutes(data.with_agent.median_minutes)} detail={`Median from opening to decision · ${data.with_agent.cases} case${data.with_agent.cases === 1 ? '' : 's'}`} />
            <Stat label="Decided without one" value={minutes(data.without_agent.median_minutes)} detail={`Median · ${data.without_agent.cases} case${data.without_agent.cases === 1 ? '' : 's'} · last 30 days`} />
          </div>
          <Card className="gap-0 py-0">
            <div className="grid grid-cols-2 divide-x">
              <section className="flex flex-col gap-3 p-5 text-sm">
                <h2 className="font-semibold">Runs this month</h2>
                {data.runs.length === 0 ? <p className="text-muted-foreground">None yet.</p> : (
                  <dl className="flex flex-col divide-y">
                    {data.runs.map((r) => (
                      <div key={`${r.state}-${r.reason}`} className="flex items-baseline justify-between py-1.5">
                        <dt className="text-muted-foreground">
                          {r.state === 'done' ? 'Suggested' : r.state === 'fallback' ? `Template: ${FALLBACK_WORDS[r.reason] ?? r.reason}` : r.state === 'discarded' ? 'Discarded (another run was going)' : r.state}
                        </dt>
                        <dd className="font-medium tabular-nums">{r.runs.toLocaleString()}</dd>
                      </div>
                    ))}
                    <div className="flex items-baseline justify-between py-1.5">
                      <dt className="text-muted-foreground">Claims or proposals hidden for lack of evidence or procedure</dt>
                      <dd className="font-medium tabular-nums">{data.dropped.toLocaleString()}</dd>
                    </div>
                  </dl>
                )}
              </section>
              <section className="flex flex-col gap-3 p-5 text-sm">
                <h2 className="font-semibold">Decided in the last 30 days</h2>
                {Object.keys(data.decided_by_type).length === 0 ? <p className="text-muted-foreground">None yet.</p> : (
                  <dl className="flex flex-col divide-y">
                    {Object.entries(data.decided_by_type).map(([type, n]) => (
                      <div key={type} className="flex items-baseline justify-between py-1.5">
                        <dt className="text-muted-foreground">{caseTypeWord(type)}</dt>
                        <dd className="font-medium tabular-nums">{n.toLocaleString()}</dd>
                      </div>
                    ))}
                  </dl>
                )}
              </section>
            </div>
            <p className="border-t px-5 py-3 text-xs text-muted-foreground">
              Times run from a case opening to a person's decision. They compare cases, not people: busy hours and case mix move them too.
            </p>
          </Card>
        </>
      )}
    </div>
  )
}

function Stat({ label, value, detail, children }: { label: string; value: string; detail: string; children?: React.ReactNode }) {
  return (
    <Card className="gap-1 p-5 text-sm">
      <h2 className="text-muted-foreground">{label}</h2>
      <p className="text-3xl font-semibold tabular-nums">{value}</p>
      <p className="text-xs text-muted-foreground">{detail}</p>
      {children}
    </Card>
  )
}
