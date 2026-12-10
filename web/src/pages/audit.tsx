import { useQuery } from '@tanstack/react-query'
import { ArrowLeft, Bot, Printer, Server, User } from 'lucide-react'
import { Link, useParams } from 'react-router'
import { api, type AuditTrail } from '@/api/client'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { exactTime, usd } from '@/lib/format'

// Who acted: a person, the automated checks, or a system job. Agent events get their own badge
// once the agent worker exists (step 10); today the only automated actor is the checks.
const PEOPLE = new Set(['reviewer', 'ops_admin', 'finance_compliance', 'support', 'customer'])

const NON_PERSON: Record<string, string> = { automated_reviewer: 'Automated checks', platform: "Operator's platform" }

const ACTIONS: Record<string, string> = {
  received: 'Withdrawal received', investigated: 'Checks ran', assigned: 'Assigned', claimed: 'Claimed',
  reassigned: 'Reassigned', held: 'Put on hold', released: 'Hold released', reinvestigated: 'Checks re-ran',
  approved: 'Approved', rejected: 'Rejected', provider_acknowledged: 'Provider acknowledged',
  provider_confirmed_paid: 'Provider confirmed paid', provider_failed: 'Provider reported a failure',
  provider_event_refused: 'Provider report refused', mismatch_flagged: 'Mismatch flagged',
}

export function AuditPage() {
  const { id = '' } = useParams()
  const { data, error, isPending } = useQuery({
    queryKey: ['audit', id],
    queryFn: () => api<AuditTrail>('GET', `/compliance/withdrawals/${id}/audit`),
  })
  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between print:hidden">
        <Link to={`/cases/${id}`} className="flex items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
          <ArrowLeft className="size-4" aria-hidden /> Back to the case
        </Link>
        <Button variant="outline" size="sm" onClick={() => window.print()}>
          <Printer className="size-4" aria-hidden /> Print
        </Button>
      </div>
      <Card className="gap-0 p-0 shadow-sm">
        {isPending ? <SkeletonRows /> : error ? <ErrorState error={error} /> : (
          <>
            <div className="border-b p-5">
              <h1 className="text-lg font-semibold">Audit trail · {data.withdrawal.external_reference}</h1>
              <p className="text-sm text-muted-foreground">
                {usd(data.withdrawal.amount_cents)} for {data.withdrawal.customer.full_name}. Read-only: the database refuses any edit or deletion of this history.
              </p>
            </div>
            {data.events.length === 0 ? <EmptyState title="No events yet" /> : (
              <ol className="p-5">
                {data.events.map((event, i) => {
                  const person = PEOPLE.has(event.actor_role)
                  const Icon = person ? User : event.actor_role === 'automated_reviewer' ? Bot : Server
                  const version = typeof event.details.policy_version === 'string' ? event.details.policy_version : null
                  return (
                    <li key={i} className="relative flex gap-4 pb-6 last:pb-0">
                      {i < data.events.length - 1 && <span className="absolute top-8 bottom-0 left-4 w-px bg-border" aria-hidden />}
                      <div className="flex size-8 shrink-0 items-center justify-center rounded-full border bg-card">
                        <Icon className="size-4 text-muted-foreground" aria-hidden />
                      </div>
                      <div className="flex flex-col gap-1 pt-1">
                        <div className="flex flex-wrap items-center gap-2 text-sm">
                          <span className="font-medium">{ACTIONS[event.action] ?? event.action}</span>
                          <span className="text-muted-foreground">by {event.actor_id}</span>
                          {!person && <Pill tone="neutral">{NON_PERSON[event.actor_role] ?? 'System'}</Pill>}
                          {version && <Pill tone="neutral">Rules {version}</Pill>}
                          {Array.isArray(event.details.procedure_version_ids) && (
                            <Pill tone="neutral">
                              {event.details.procedure_version_ids.length === 0 ? 'No procedures on screen'
                                : `Procedures on screen: ${event.details.procedure_version_ids.map((id) => `#${id}`).join(', ')}`}
                            </Pill>
                          )}
                        </div>
                        <time className="text-xs text-muted-foreground" dateTime={event.occurred_at}>{exactTime(event.occurred_at)}</time>
                        {typeof event.details.note === 'string' && <p className="text-sm text-muted-foreground">“{event.details.note}”</p>}
                      </div>
                    </li>
                  )
                })}
              </ol>
            )}
          </>
        )}
      </Card>
    </div>
  )
}
