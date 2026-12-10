// The agent's suggestion on a case: below the evidence, labelled, every claim with its records.
// It is advice: the recommendation, the checks and the decision stay the reviewer's.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Bot, ChevronDown, RefreshCw } from 'lucide-react'
import { useState } from 'react'
import { api, ApiError, currentUser } from '@/api/client'
import { Pill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { ACTION_WORDS, DROP_WORDS, FALLBACK_WORDS, type AgentView } from '@/lib/agent'
import { exactTime, statusWord } from '@/lib/format'

const canRun = () => ['reviewer', 'ops_admin', 'finance_compliance'].includes(currentUser().role)

// A cited record as a short chip: its ID without the kind prefix, the kind on hover.
const citeText = (id: string) => (id.split(':').slice(1).join(':') || id).slice(0, 24)

export function AgentPanel({ caseId }: { caseId: string }) {
  const queryClient = useQueryClient()
  const [showReply, setShowReply] = useState(false)
  const { data, error } = useQuery({
    queryKey: ['agent', caseId],
    queryFn: () => api<AgentView>('GET', `/cases/${caseId}/agent`),
    // Until a run has finished, look again shortly: the worker picks cases up every few seconds.
    refetchInterval: (q) => (!q.state.data?.suggestion || q.state.data.suggestion.state === 'running' ? 5000 : false),
  })
  const run = useMutation({
    mutationFn: () => api<AgentView>('POST', `/cases/${caseId}/agent/run`),
    onSuccess: (out) => queryClient.setQueryData(['agent', caseId], out),
  })
  if (error) return null // The case stands on its own without the agent.
  const s = data?.suggestion
  const simulated = data?.model === 'simulated' || s?.model === 'simulated'
  return (
    <section className="rounded-xl border border-dashed bg-card" aria-label="Agent suggestion">
      <div className="flex flex-wrap items-center gap-2 border-b px-4 py-3">
        <Bot className="size-4 text-muted-foreground" aria-hidden />
        <h2 className="text-sm font-semibold">Agent suggestion</h2>
        {simulated && <Pill tone="neutral" outline>Simulated model, no LLM</Pill>}
        <span className="ml-auto"><Pill tone="neutral">You decide</Pill></span>
      </div>
      <div className="flex flex-col gap-3 p-4 text-sm">
        {!s ? (
          <p className="text-muted-foreground">
            {data?.model === 'none' ? 'No model is configured; the evidence above is the whole record.' : 'Not ready yet. Nothing waits on it: the case is complete without it.'}
          </p>
        ) : s.state === 'running' ? (
          <p className="text-muted-foreground">Gathering the evidence and drafting, at most 30 seconds.</p>
        ) : (
          <>
            {s.stale && (
              <p className="rounded-md bg-attention-soft p-2 text-attention-ink" role="status">The evidence changed since this ran. Re-run it for a current suggestion.</p>
            )}
            {s.template && (
              <p className="text-xs text-muted-foreground">
                Template summary{s.reason ? `: ${FALLBACK_WORDS[s.reason] ?? s.reason}` : ': no claim the model made was supported by the evidence'}.
              </p>
            )}
            {s.summary && <p>{s.summary}</p>}
            {s.claims.length > 0 && (
              <ul className="flex flex-col gap-1.5">
                {s.claims.map((c, i) => (
                  <li key={i}>
                    {c.text}{' '}
                    <span className="inline-flex flex-wrap gap-1 align-middle">
                      {c.cites.map((cite) => <code key={cite.id} title={`${statusWord(cite.kind)}: ${cite.id}`} className="rounded bg-muted px-1 text-xs">{citeText(cite.id)}</code>)}
                    </span>
                  </li>
                ))}
              </ul>
            )}
            {s.proposal && (
              <div className="rounded-md bg-muted p-3">
                <p><span className="text-muted-foreground">Suggested next step: </span><span className="font-medium">{ACTION_WORDS[s.proposal.action] ?? s.proposal.action}</span></p>
                <p className="text-muted-foreground">{s.proposal.why}</p>
              </div>
            )}
            {s.dropped.length > 0 && (
              <p className="text-xs text-muted-foreground">
                {s.dropped.length} item{s.dropped.length === 1 ? '' : 's'} hidden: {s.dropped.map((d) => `a ${d.kind} that ${DROP_WORDS[d.reason] ?? d.reason}`).join('; ')}.
              </p>
            )}
            {s.reply_draft && (
              <div>
                <button type="button" className="flex items-center gap-1 text-xs font-medium text-link" onClick={() => setShowReply(!showReply)} aria-expanded={showReply}>
                  <ChevronDown className="size-3.5" aria-hidden /> Customer reply draft
                </button>
                {showReply && <pre className="mt-2 rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap">{s.reply_draft}</pre>}
              </div>
            )}
            <p className="text-xs text-muted-foreground">
              {s.model ?? 'No model'} · {exactTime(s.finished_at ?? s.started_at)} · run {s.run_id}
            </p>
          </>
        )}
        {canRun() && data?.model !== 'none' && (!s || s.stale || s.state === 'fallback') && (
          <Button variant="outline" size="sm" className="w-fit" disabled={run.isPending} onClick={() => run.mutate()}>
            <RefreshCw className="size-3.5" aria-hidden /> {s ? 'Re-run the agent' : 'Run the agent now'}
          </Button>
        )}
        {run.error && <p className="text-danger-ink" role="alert">{run.error instanceof ApiError ? run.error.message : 'The run failed.'}</p>}
      </div>
    </section>
  )
}
