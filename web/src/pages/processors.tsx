import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ExternalLink, Upload } from 'lucide-react'
import { useState } from 'react'
import { Link } from 'react-router'
import { api, ApiError, currentUser, uploadJSON, type ProcessorAdapter, type ProcessorReportSummary } from '@/api/client'
import { ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { statusWord } from '@/lib/format'
import { meaningWord } from '@/pages/processor-case'

// Settings > Processors: each adapter, what it's built from, the words it knows, and uploading
// its decline and chargeback report.
export function ProcessorsPage() {
  const { data, error, isPending } = useQuery({
    queryKey: ['processors'],
    queryFn: () => api<{ adapters: ProcessorAdapter[] }>('GET', '/processors'),
  })
  const [selected, setSelected] = useState('generic')
  const adapter = data?.adapters.find((a) => a.name === selected)
  return (
    <div className="flex flex-col gap-6 pt-2">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Processors</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          How each payment processor connects. An unknown status word blocks payouts until someone maps it.
        </p>
      </div>
      {isPending ? <Card><SkeletonRows rows={6} /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <div className="grid grid-cols-4 items-start gap-4">
          <nav className="flex flex-col gap-1" aria-label="Adapters">
            {data.adapters.map((a) => (
              <button
                key={a.name}
                type="button"
                onClick={() => setSelected(a.name)}
                aria-current={a.name === selected}
                className={`flex items-center justify-between gap-2 rounded-lg px-3 py-2 text-left text-sm hover:bg-muted ${a.name === selected ? 'bg-muted font-medium' : ''}`}
              >
                {a.label}
                {a.example && <Pill tone="neutral" outline>Example</Pill>}
              </button>
            ))}
          </nav>
          {adapter && <AdapterDetail key={adapter.name} a={adapter} />}
        </div>
      )}
    </div>
  )
}

function AdapterDetail({ a }: { a: ProcessorAdapter }) {
  const canUpload = currentUser().role === 'ops_admin'
  return (
    <div className="col-span-3 flex flex-col gap-4">
      <Card className="gap-3 p-5">
        <div className="flex items-center gap-2">
          <h2 className="text-lg font-semibold">{a.label}</h2>
          {a.example && <Pill tone="attention">Built from public documentation, not a partnership</Pill>}
        </div>
        <p className="text-sm text-muted-foreground">{a.basis}</p>
        {a.sources && a.sources.length > 0 && (
          <ul className="flex flex-col gap-1 text-sm">
            {a.sources.map((src) => (
              <li key={src}><a href={src} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-link hover:underline">{src}<ExternalLink className="size-3" aria-hidden /></a></li>
            ))}
          </ul>
        )}
        <dl className="grid grid-cols-2 gap-4 border-t pt-3 text-sm">
          <div><dt className="text-xs text-muted-foreground">Signature</dt><dd>{a.signature}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Webhook</dt><dd>POST /processors/{a.name}/events · {a.webhook_encoding === 'form' ? 'form-encoded' : 'JSON'}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Report columns</dt><dd>{a.report_columns.join(', ')}</dd></div>
          <div><dt className="text-xs text-muted-foreground">Report dates and amounts</dt><dd>{a.report_dates}; {a.report_amounts}</dd></div>
        </dl>
      </Card>
      <Card className="gap-3 p-5">
        <div className="flex items-baseline justify-between">
          <h3 className="text-sm font-semibold">Status words</h3>
          <span className="text-xs text-muted-foreground">{a.status_map.version === 0 ? 'Built in (version 0)' : `Version ${a.status_map.version}`}</span>
        </div>
        <div className="grid grid-cols-2 gap-4">
          {Object.entries(a.status_map.statuses).map(([kind, words]) => (
            <table key={kind} className="w-full text-sm">
              <thead><tr><th className="pb-2 text-left text-xs font-medium text-muted-foreground">{kind === 'deposit' ? 'Deposit word' : 'Payout word'}</th><th className="pb-2 text-left text-xs font-medium text-muted-foreground">Means</th></tr></thead>
              <tbody>
                {Object.entries(words).sort(([x], [y]) => x.localeCompare(y)).map(([word, meaning]) => (
                  <tr key={word} className="border-t"><td className="py-1.5 font-mono text-xs">{word}</td><td className="py-1.5">{meaningWord(meaning)}</td></tr>
                ))}
              </tbody>
            </table>
          ))}
        </div>
        <p className="text-xs text-muted-foreground">New words are added from the case a word opens, with a note; a mapped word never changes meaning.</p>
      </Card>
      {canUpload && <ReportUpload a={a} />}
    </div>
  )
}

function ReportUpload({ a }: { a: ProcessorAdapter }) {
  const queryClient = useQueryClient()
  const [file, setFile] = useState<File | null>(null)
  const [tracker, setTracker] = useState<File | null>(null)
  const send = useMutation({
    mutationFn: () => uploadJSON<ProcessorReportSummary>(
      `/processors/${a.name}/reports?filename=${encodeURIComponent(file!.name)}`,
      { file: file!, ...(tracker ? { tracker } : {}) },
    ),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['cases'] }),
  })
  const r = send.data
  return (
    <Card className="gap-3 p-5">
      <h3 className="text-sm font-semibold">Upload a decline and chargeback report</h3>
      <p className="text-sm text-muted-foreground">
        In this processor's own columns. Every row is accounted for, and each one that can't be applied becomes a case.
        Sending the same file again changes nothing.
      </p>
      <div className="flex flex-wrap items-end gap-4 text-sm">
        <label className="flex flex-col gap-1"><span className="font-medium">Report (CSV)</span>
          <input type="file" accept=".csv,text/csv" onChange={(e) => setFile(e.target.files?.[0] ?? null)} className="text-sm" />
        </label>
        <label className="flex flex-col gap-1"><span className="font-medium">Your tracker <span className="font-normal text-muted-foreground">(optional: reference, status)</span></span>
          <input type="file" accept=".csv,text/csv" onChange={(e) => setTracker(e.target.files?.[0] ?? null)} className="text-sm" />
        </label>
        <Button onClick={() => send.mutate()} disabled={!file || send.isPending}><Upload className="size-4" aria-hidden />{send.isPending ? 'Reading…' : 'Upload'}</Button>
      </div>
      {send.error && <p className="text-sm text-danger-ink" role="alert">{send.error instanceof ApiError ? send.error.problems.map((p) => p.message).join(' ') : 'Upload failed.'}</p>}
      {r && (
        <div className="flex flex-col gap-3 border-t pt-3 text-sm" aria-live="polite">
          <p className="font-medium">
            {r.duplicate ? 'Already received: nothing applied again.' : `${r.rows} rows read.`}
            {r.withdrawals_rechecked > 0 && ` ${r.withdrawals_rechecked} open withdrawals re-checked.`}
          </p>
          <div className="flex flex-wrap gap-2">
            {Object.entries(r.outcomes).map(([o, n]) => <Pill key={o} tone={o === 'applied' ? 'success' : o === 'no_change' ? 'neutral' : 'attention'}>{statusWord(o)}: {n}</Pill>)}
            {r.already_on_file > 0 && <Pill tone="neutral">Already on file: {r.already_on_file}</Pill>}
            {(r.row_problems ?? []).length > 0 && <Pill tone="danger">Unreadable rows: {new Set((r.row_problems ?? []).map((p) => p.row)).size}</Pill>}
          </div>
          {r.discrepancy && <p className="text-attention-ink">The report and the webhooks disagree: {r.discrepancy.report_only.length} only in the report, {r.discrepancy.webhook_only.length} only by webhook.</p>}
          {r.tracker_only.length > 0 && <p className="text-attention-ink">In your tracker but not the report: {r.tracker_only.join(', ')}</p>}
          {r.cases.length > 0 && (
            <ul className="flex flex-wrap gap-2">
              {r.cases.map((c) => <li key={c.id}><Link to={`/cases/${c.id}`} className="text-link hover:underline">{statusWord(c.kind)} {c.id.slice(0, 8)}</Link></li>)}
            </ul>
          )}
        </div>
      )}
    </Card>
  )
}
