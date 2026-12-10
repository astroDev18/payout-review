import { useQuery } from '@tanstack/react-query'
import { ArrowLeft } from 'lucide-react'
import { Link, useNavigate, useParams } from 'react-router'
import { api, type CaseSummary } from '@/api/client'
import type { components } from '@/api/schema'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { HardStop, RecommendationPill, StatusPill } from '@/components/status'
import { Card } from '@/components/ui/card'
import {
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow,
} from '@/components/ui/table'
import { caseTypeWord, exactTime, statusWord, usd, agoPhrase } from '@/lib/format'

type CustomerProfile = components['schemas']['CustomerProfile']

// One customer: their account, and every case about them, of any type, newest first.
export function CustomerPage() {
  const { id = '' } = useParams()
  const navigate = useNavigate()
  const profile = useQuery({
    queryKey: ['customer', id],
    queryFn: () => api<CustomerProfile>('GET', `/customers/${encodeURIComponent(id)}`),
  })
  const cases = useQuery({
    queryKey: ['cases', 'customer', id],
    queryFn: () => api<CaseSummary[]>('GET', `/cases?limit=100&customer_id=${encodeURIComponent(id)}`),
  })
  const c = profile.data?.context
  const rows = [...(cases.data ?? [])].sort((a, b) => Date.parse(b.opened_at) - Date.parse(a.opened_at))

  return (
    <div className="flex flex-col gap-4">
      <button onClick={() => navigate(-1)} className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Back
      </button>
      <Card className="gap-0 p-5 shadow-sm">
        {profile.isPending ? <SkeletonRows rows={3} /> : profile.error ? <ErrorState error={profile.error} /> : c && (
          <div className="flex flex-col gap-4">
            <div>
              <p className="text-sm text-muted-foreground">Customer {id}</p>
              <h1 className="text-3xl font-semibold tracking-tight">{c.full_name}</h1>
            </div>
            <dl className="grid grid-cols-4 gap-4 text-sm">
              <div><dt className="text-xs text-muted-foreground">Identity check</dt><dd className="font-medium">{statusWord(c.kyc_status)}</dd></div>
              <div><dt className="text-xs text-muted-foreground">Account</dt><dd className="font-medium">{statusWord(c.account_status)}</dd></div>
              <div><dt className="text-xs text-muted-foreground">Wallet balance</dt><dd className="font-medium">{usd(c.balance_cents)}</dd></div>
              <div><dt className="text-xs text-muted-foreground">Customer since</dt><dd className="font-medium">{new Date(c.customer_since).toLocaleDateString('en-US', { dateStyle: 'medium' })}</dd></div>
            </dl>
          </div>
        )}
      </Card>
      <Card className="gap-0 py-0 shadow-sm">
        <div className="border-b px-5 py-3">
          <h2 className="text-sm font-semibold">Cases about this customer</h2>
          <p className="text-xs text-muted-foreground">Every type, newest first. A reviewer sees unclaimed cases and their own.</p>
        </div>
        {cases.isPending ? <SkeletonRows rows={4} /> : cases.error ? <ErrorState error={cases.error} /> : rows.length === 0 ? (
          <EmptyState title="No cases about this customer">Cases appear here as withdrawals, alerts and payment events arrive.</EmptyState>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="pl-5">Case</TableHead>
                <TableHead>Recommendation</TableHead>
                <TableHead className="text-right">Amount</TableHead>
                <TableHead>Opened</TableHead>
                <TableHead className="pr-5">Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((row) => (
                <TableRow key={row.id} className="cursor-pointer" onClick={() => navigate(`/cases/${row.id}`)}>
                  <TableCell className="pl-5">
                    <Link to={`/cases/${row.id}`} className="font-medium text-link hover:underline" onClick={(e) => e.stopPropagation()}>
                      {row.external_reference ?? row.id.slice(0, 8)}
                    </Link>
                    <div className="text-xs text-muted-foreground">{caseTypeWord(row.case_type)}</div>
                  </TableCell>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      <RecommendationPill outcome={row.recommendation} />
                      {row.blocks_approval && <HardStop />}
                    </div>
                  </TableCell>
                  <TableCell className="text-right font-medium">{usd(row.amount_cents)}</TableCell>
                  <TableCell className="text-muted-foreground" title={exactTime(row.opened_at)}>{agoPhrase(row.opened_at)}</TableCell>
                  <TableCell className="pr-5"><StatusPill status={row.status} /></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Card>
    </div>
  )
}
