import { useQuery } from '@tanstack/react-query'
import { ArrowDownLeft, ArrowUpRight } from 'lucide-react'
import type { ReactNode } from 'react'
import { api } from '@/api/client'
import type { components } from '@/api/schema'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { Card } from '@/components/ui/card'
import {
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow,
} from '@/components/ui/table'
import { exactTime, agoPhrase } from '@/lib/format'

type Integration = components['schemas']['Integration']
type Page = components['schemas']['Integrations']

const stateLook: Record<Integration['state'], { tone: 'success' | 'attention' | 'danger' | 'neutral'; word: string }> = {
  ok: { tone: 'success', word: 'Working' },
  quiet: { tone: 'neutral', word: 'Quiet' }, // Not a fault (nights are quiet), so not amber.
  never: { tone: 'neutral', word: 'Nothing yet' },
  attention: { tone: 'danger', word: 'Needs a look' },
  manual: { tone: 'neutral', word: 'A person applies' },
  off: { tone: 'neutral', word: 'Not connected' },
}

// Every partner the service talks to: what sends to us, what we call, whether each is the real
// system or a simulator, and when it last worked. A feed that stops is the failure nobody
// notices otherwise: cases wait on data that never arrives.
export function IntegrationsPage() {
  const { data, error, isPending } = useQuery({
    queryKey: ['integrations'],
    queryFn: () => api<Page>('GET', '/ops/integrations'),
    refetchInterval: 30_000,
  })
  const inbound = data?.integrations.filter((i) => i.direction === 'in') ?? []
  const outbound = data?.integrations.filter((i) => i.direction === 'out') ?? []
  const simulated = data?.integrations.filter((i) => i.simulated).length ?? 0
  const needsLook = data?.integrations.filter((i) => i.state === 'attention').length ?? 0

  return (
    <div className="flex flex-col gap-6">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Integrations</h1>
        <p className="text-sm text-muted-foreground">
          Every system this service talks to, and when each last worked.
        </p>
      </div>
      {data && (needsLook > 0 || simulated > 0) && (
        <div className="flex flex-wrap gap-2">
          {needsLook > 0 && <Pill tone="danger">{needsLook} {needsLook === 1 ? 'needs' : 'need'} a look</Pill>}
          {simulated > 0 && <Pill tone="attention" outline>{simulated} simulated: not the operator's real system</Pill>}
        </div>
      )}
      {error ? <ErrorState error={error} /> : isPending ? <Card className="py-0"><SkeletonRows rows={6} /></Card> : (
        <>
          <Section title="They send to us" icon={<ArrowDownLeft className="size-4" aria-hidden />} rows={inbound} countLabel="Last 24 h" />
          <Section title="We call them" icon={<ArrowUpRight className="size-4" aria-hidden />} rows={outbound} countLabel="Waiting" />
          <p className="text-xs text-muted-foreground">Checked {exactTime(data.checked_at)}. Refreshes every 30 seconds.</p>
        </>
      )}
    </div>
  )
}

function Section({ title, icon, rows, countLabel }: { title: string; icon: ReactNode; rows: Integration[]; countLabel: string }) {
  return (
    <section className="flex flex-col gap-2" aria-label={title}>
      <h2 className="flex items-center gap-1.5 text-sm font-semibold">{icon}{title}</h2>
      <Card className="gap-0 py-0 shadow-sm">
        {!rows.length ? <EmptyState title="Nothing connected" /> : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Integration</TableHead><TableHead>Connected to</TableHead><TableHead>State</TableHead>
                <TableHead>Last worked</TableHead><TableHead className="text-right">{countLabel}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((i) => {
                const look = stateLook[i.state]
                const count = i.direction === 'in' ? i.last_24h : i.waiting
                return (
                  <TableRow key={i.key}>
                    <TableCell className="max-w-md whitespace-normal">
                      <div className="font-medium">{i.name}</div>
                      {i.detail && <div className="text-xs text-muted-foreground">{i.detail}</div>}
                    </TableCell>
                    <TableCell>
                      <code className="font-mono text-xs">{i.connection}</code>
                      {i.simulated && <div><Pill tone="attention" outline>Simulated</Pill></div>}
                    </TableCell>
                    <TableCell><Pill tone={look.tone}>{look.word}</Pill></TableCell>
                    <TableCell className="text-sm" title={i.last_at ? exactTime(i.last_at) : undefined}>{i.last_at ? agoPhrase(i.last_at) : '—'}</TableCell>
                    <TableCell className="text-right tabular-nums">{count ?? '—'}</TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        )}
      </Card>
    </section>
  )
}
