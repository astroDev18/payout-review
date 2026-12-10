import { useMutation } from '@tanstack/react-query'
import { AlertTriangle, Download, FileSpreadsheet, Lock, Play, ShieldCheck, Upload } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import {
  ApiError, currentUser, sampleFile, upload, uploadJSON, type BacktestColumns, type BacktestDisagreement,
  type BacktestOptions, type BacktestReport, type ReconcileOptions, type ReconcileReport,
} from '@/api/client'
import { ErrorState } from '@/components/states'
import { Pill, RecommendationPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Choice } from '@/components/choice'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { exactTime, plural, usd } from '@/lib/format'
import { cn } from '@/lib/utils'

const FIELD_LABELS: Record<string, string> = {
  withdrawal_id: 'Withdrawal ID', customer_id: 'Customer ID', payout_method_id: 'Payout method ID', amount: 'Amount',
  requested_at: 'Requested at', decision: 'Reviewer decision', reviewer: 'Reviewer', note: 'Note',
  reference: 'Reference', status: 'Status', reason: 'Decline reason', date: 'Date',
}
const MEANING_LABELS: Record<string, string> = {
  approve: 'Approve', hold: 'Hold', reject: 'Reject', open: 'Still open', resolved: 'Resolved',
}
const FORMAT_LABELS: Record<string, string> = {
  rfc3339: 'ISO with offset', iso_local: 'ISO, local time', us_24h: 'US, 24-hour', us_12h: 'US, AM/PM', unix_seconds: 'Unix seconds',
}
const NOT_SCORED_WORDS: Record<string, string> = {
  no_customer_data: 'No customer data', unknown_payout_method: 'Unknown payout method',
  payout_method_added_later: 'Method added later', status_unknown_at_time: 'Status unknown then',
}
const UNMATCHED_WORDS: Record<string, string> = {
  no_deposit: 'No deposit on file', amount_differs: 'Amount differs', customer_differs: 'Different customer',
}

// Backtest: an operator's past month, re-judged by the current rules as of each request time.
// Two kinds: payouts against their reviewers' decisions, and a decline report against their
// chargeback tracker. Nothing is saved: the file stays in the browser and is sent per run.
export function BacktestPage() {
  const [kind, setKind] = useState<'payouts' | 'reconciliation'>('payouts')
  if (currentUser().role !== 'ops_admin') {
    return <Card className="mt-2"><ErrorState error={new ApiError(403, null, [])} /></Card>
  }
  return (
    <div className="flex flex-col gap-6 pt-2">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Backtest</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          What the product would have done with last month's work, judged on what was known at the time.
        </p>
      </div>
      <div className="flex gap-1 self-start rounded-lg border bg-card p-1" role="tablist" aria-label="Backtest kind">
        {([['payouts', 'Payouts and decisions'], ['reconciliation', 'Declines and chargebacks']] as const).map(([value, label]) => (
          <button
            key={value} type="button" role="tab" aria-selected={kind === value} onClick={() => setKind(value)}
            className={cn('rounded-md px-3 py-1.5 text-sm font-medium',
              kind === value ? 'bg-brand-soft text-brand-ink' : 'text-muted-foreground hover:bg-muted')}
          >
            {label}
          </button>
        ))}
      </div>
      {kind === 'payouts' ? <PayoutBacktest /> : <ReconciliationBacktest />}
    </div>
  )
}

// --- Shared pieces ---

function NothingSaved() {
  return (
    <p className="flex items-center gap-1.5 text-xs text-muted-foreground">
      <ShieldCheck className="size-3.5 text-success-ink" aria-hidden />
      Nothing is saved. The file is read in memory, scored read-only, and discarded after the report. No money moves.
    </p>
  )
}

function DropZone({ label, hint, file, onFile }: { label: string; hint: string; file: File | null; onFile: (f: File) => void }) {
  const input = useRef<HTMLInputElement>(null)
  const [over, setOver] = useState(false)
  return (
    <div
      onDragOver={(e) => { e.preventDefault(); setOver(true) }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => {
        e.preventDefault()
        setOver(false)
        const dropped = e.dataTransfer.files[0]
        if (dropped) onFile(dropped)
      }}
      className={cn('flex flex-1 flex-col items-center justify-center gap-2 rounded-xl border border-dashed px-6 py-8 text-center',
        over ? 'border-brand bg-brand-soft' : 'bg-card')}
    >
      <FileSpreadsheet className="size-6 text-subtle" aria-hidden />
      <p className="text-sm font-medium">{file ? file.name : label}</p>
      <p className="text-xs text-muted-foreground">{file ? `${(file.size / 1024).toFixed(1)} KB, ready to map` : hint}</p>
      <input ref={input} type="file" accept=".csv,text/csv" className="sr-only" aria-label={label}
        onChange={(e) => { const chosen = e.target.files?.[0]; if (chosen) onFile(chosen); e.target.value = '' }} />
      <Button variant="outline" size="sm" onClick={() => input.current?.click()}>
        <Upload className="size-4" aria-hidden /> {file ? 'Choose another' : 'Choose file'}
      </Button>
    </div>
  )
}

function Problems({ error }: { error: unknown }) {
  if (!(error instanceof ApiError) || error.status !== 422) return <ErrorState error={error} />
  return (
    <div className="flex flex-col gap-1.5 rounded-lg bg-danger-soft px-4 py-3 text-sm text-danger-ink" role="alert">
      <p className="font-medium">The file couldn't be read as mapped:</p>
      <ul className="list-disc pl-5">
        {error.problems.map((p, i) => <li key={i}>{p.message}</li>)}
      </ul>
    </div>
  )
}

function Stat({ label, value, detail, tone }: { label: string; value: ReactNode; detail?: ReactNode; tone?: 'success' | 'attention' | 'danger' }) {
  return (
    <Card className="gap-1 bg-tint p-5">
      <p className="text-xs font-medium tracking-wide text-muted-foreground uppercase">{label}</p>
      <p className={cn('text-3xl font-semibold tabular-nums', tone === 'success' && 'text-success-ink',
        tone === 'attention' && 'text-attention-ink', tone === 'danger' && 'text-danger-ink')}>{value}</p>
      {detail && <p className="text-sm text-muted-foreground">{detail}</p>}
    </Card>
  )
}

function MappingRow({ field, required, columns, value, onChange }: {
  field: string; required: boolean; columns: BacktestColumns; value: string | undefined; onChange: (v: string) => void
}) {
  const samples = columns.headers.find((h) => h.name === value)?.samples ?? []
  return (
    <div className="flex items-center gap-3">
      <span className="w-40 shrink-0 text-sm">{FIELD_LABELS[field] ?? field}{required ? '' : <span className="text-muted-foreground"> (optional)</span>}</span>
      <div className="flex min-w-0 items-center gap-3">
        <Choice className="w-56 shrink-0" label={`Column for ${FIELD_LABELS[field] ?? field}`} value={value} onChange={onChange}
          placeholder={required ? 'Choose a column…' : 'Not in this file'}
          options={columns.headers.map((h) => ({ value: h.name, label: h.name }))} />
        <span className="truncate text-xs text-muted-foreground">{samples.join(' · ')}</span>
      </div>
    </div>
  )
}

function WordMapping({ columns, mapping, setMapping }: {
  columns: BacktestColumns; mapping: Record<string, string>; setMapping: (m: Record<string, string>) => void
}) {
  return (
    <div className="flex flex-col gap-2">
      {columns.words.map((w) => (
        <div key={w.value} className="flex items-center gap-3">
          <span className="w-40 shrink-0 truncate text-sm">“{w.value}” <span className="text-muted-foreground">× {w.count}</span></span>
          <Choice className="w-56" label={`Meaning of ${w.value}`} value={mapping[w.value]} placeholder="Not mapped (row refused)"
            onChange={(v) => {
              const next = { ...mapping }
              if (v) next[w.value] = v
              else delete next[w.value]
              setMapping(next)
            }}
            options={(columns.meanings ?? []).map((m) => ({ value: m, label: MEANING_LABELS[m] ?? m }))} />
        </div>
      ))}
    </div>
  )
}

function suggestedWords(columns: BacktestColumns): Record<string, string> {
  return Object.fromEntries(columns.words.filter((w) => w.suggested).map((w) => [w.value, w.suggested!]))
}

function saveBlob(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = name
  link.click()
  URL.revokeObjectURL(url)
}

// --- Payouts ---

function PayoutBacktest() {
  const [file, setFile] = useState<File | null>(null)
  const [columns, setColumns] = useState<BacktestColumns | null>(null)
  const [options, setOptions] = useState<BacktestOptions | null>(null)
  const inspect = useMutation({
    mutationFn: async (chosen: File) => uploadJSON<BacktestColumns>('/ops/backtests/columns?kind=payouts', { file: chosen }),
    onSuccess: (found, chosen) => {
      setFile(chosen)
      setColumns(found)
      setOptions({
        columns: found.suggested, decisions: suggestedWords(found) as BacktestOptions['decisions'], amount_unit: 'dollars',
        date_format: found.suggested.requested_at ? guessFormat(found) : '', minutes_per_case: 6,
      } as BacktestOptions)
      run.reset()
    },
  })
  const run = useMutation({ mutationFn: () => uploadJSON<BacktestReport>('/ops/backtests', { file: file!, options: options! }) })
  const download = useMutation({
    mutationFn: async () => saveBlob(await (await upload('/ops/backtests?format=csv', { file: file!, options: options! })).blob(), 'backtest-report.csv'),
  })
  const useSample = useMutation({ mutationFn: async () => inspect.mutateAsync(await sampleFile('payouts.csv')) })

  return (
    <>
      <Card className="gap-4 p-6">
        <div className="flex items-start justify-between gap-6">
          <div>
            <h2 className="text-base font-semibold">1. Your payouts</h2>
            <p className="text-sm text-muted-foreground">A CSV of last month's withdrawals with what your reviewer decided. Any column names work; you map them next.</p>
          </div>
          <Button variant="outline" size="sm" onClick={() => useSample.mutate()} disabled={useSample.isPending}>
            <FileSpreadsheet className="size-4" aria-hidden /> Try the sample file
          </Button>
        </div>
        <DropZone label="Drop a payouts CSV here" hint="Up to 50,000 rows or 25 MB" file={file} onFile={(f) => inspect.mutate(f)} />
        <NothingSaved />
        {inspect.error && <Problems error={inspect.error} />}
      </Card>

      {columns && options && (
        <Card className="gap-5 p-6">
          <div>
            <h2 className="text-base font-semibold">2. Map the columns</h2>
            <p className="text-sm text-muted-foreground">
              {plural(columns.rows, 'row')} found. Suggestions are filled in; check each one. Dates and amounts are read
              only as you say, never guessed.
            </p>
          </div>
          <div className="grid grid-cols-2 gap-8">
            <div className="flex flex-col gap-2.5">
              <h3 className="text-sm font-semibold">Columns</h3>
              {[...columns.required, ...columns.optional].map((field) => (
                <MappingRow key={field} field={field} required={columns.required.includes(field)} columns={columns}
                  value={options.columns[field]}
                  onChange={(v) => {
                    const next = { ...options.columns }
                    if (v) next[field] = v
                    else delete next[field]
                    setOptions({ ...options, columns: next })
                  }} />
              ))}
            </div>
            <div className="flex flex-col gap-5">
              <div className="flex flex-col gap-2.5">
                <h3 className="text-sm font-semibold">What each decision means</h3>
                <WordMapping columns={columns} mapping={options.decisions} setMapping={(decisions) => setOptions({ ...options, decisions: decisions as BacktestOptions['decisions'] })} />
              </div>
              <div className="flex flex-col gap-2.5">
                <h3 className="text-sm font-semibold">Formats</h3>
                <LabeledField label="Amounts are in">
                  <Choice className="w-56" label="Amount unit" value={options.amount_unit}
                    onChange={(v) => setOptions({ ...options, amount_unit: v as 'dollars' | 'cents' })}
                    options={[{ value: 'dollars', label: 'Dollars ($1,234.50)' }, { value: 'cents', label: 'Cents (123450)' }]} />
                </LabeledField>
                <LabeledField label="Dates are written as">
                  <Choice className="w-80" label="Date format" value={options.date_format}
                    onChange={(v) => setOptions({ ...options, date_format: v as BacktestOptions['date_format'], time_zone: undefined })}
                    options={columns.date_formats.map((f) => ({ value: f.name, label: `${FORMAT_LABELS[f.name] ?? f.name}: ${f.example}` }))} />
                </LabeledField>
                {columns.date_formats.find((f) => f.name === options.date_format)?.needs_time_zone && (
                  <LabeledField label="Time zone">
                    <Input className="w-56" aria-label="Time zone" placeholder="America/Chicago" value={options.time_zone ?? ''}
                      onChange={(e) => setOptions({ ...options, time_zone: e.target.value })} />
                  </LabeledField>
                )}
                <LabeledField label="Minutes per case">
                  <Input className="w-24" type="number" min={1} max={480} aria-label="Minutes per case" value={options.minutes_per_case}
                    onChange={(e) => setOptions({ ...options, minutes_per_case: Number(e.target.value) })} />
                  <span className="text-xs text-muted-foreground">Your reviewers' average, for hours saved.</span>
                </LabeledField>
              </div>
            </div>
          </div>
          <div className="flex items-center gap-3">
            <Button onClick={() => run.mutate()} disabled={run.isPending}>
              <Play className="size-4" aria-hidden /> {run.isPending ? 'Scoring…' : 'Run backtest'}
            </Button>
            <span className="text-xs text-muted-foreground">Under the rules in force now.</span>
          </div>
          {run.error && <Problems error={run.error} />}
        </Card>
      )}

      {run.data && <PayoutReport report={run.data} onDownload={() => download.mutate()} downloading={download.isPending} />}
    </>
  )
}

function guessFormat(columns: BacktestColumns): string {
  // Only rfc3339 is pre-selected, and only when every sample carries an offset; anything else the
  // person must choose, since a local date read in the wrong format would be a silent guess.
  const samples = columns.headers.find((h) => h.name === columns.suggested.requested_at)?.samples ?? []
  return samples.length > 0 && samples.every((s) => /T\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:\d\d)$/.test(s)) ? 'rfc3339' : ''
}

function LabeledField({ label, children }: { label: string; children: ReactNode }) {
  const id = useId()
  return (
    <div className="flex items-center gap-3" id={id}>
      <span className="w-40 shrink-0 text-sm">{label}</span>
      <div className="flex items-center gap-3">{children}</div>
    </div>
  )
}

// Hours saved, as the server computes it: cleared-and-agreed × minutes ÷ 60, in tenths, half up.
function hoursSaved(clearedAgreed: number, minutes: number): string {
  const tenths = Math.floor((clearedAgreed * minutes) / 6 + 0.5)
  return `${Math.floor(tenths / 10)}.${tenths % 10}`
}

type Verdict = 'reviewer' | 'product'

// Who was right on each disagreement, kept in this browser per report: a working note for the
// person reading it, not a record the product relies on.
function useVerdicts(report: BacktestReport) {
  const key = `backtest-verdicts:${report.policy_version}:${report.rows_in_file}:${report.scored}`
  const [verdicts, setVerdicts] = useState<Record<number, Verdict>>(() => {
    try { return JSON.parse(localStorage.getItem(key) ?? '{}') } catch { return {} }
  })
  useEffect(() => { localStorage.setItem(key, JSON.stringify(verdicts)) }, [key, verdicts])
  const mark = (row: number, v: Verdict) => setVerdicts((all) => {
    const next = { ...all }
    if (next[row] === v) delete next[row]
    else next[row] = v
    return next
  })
  return { verdicts, mark }
}

function PayoutReport({ report, onDownload, downloading }: { report: BacktestReport; onDownload: () => void; downloading: boolean }) {
  const [tab, setTab] = useState<'looser' | 'stricter'>('looser')
  const w = report.workload
  const [minutes, setMinutes] = useState(w.minutes_per_case)
  const validMinutes = minutes > 0 && minutes <= 480
  const hours = validMinutes ? hoursSaved(w.cleared_agreed, minutes) : '—'
  const rows = tab === 'looser' ? report.looser_cases : report.stricter_cases
  const { verdicts, mark } = useVerdicts(report)
  const all = [...report.looser_cases, ...report.stricter_cases]
  const reviewerRight = all.filter((d) => verdicts[d.row] === 'reviewer').length
  const productRight = all.filter((d) => verdicts[d.row] === 'product').length
  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-end justify-between gap-6">
        <div>
          <h2 className="text-lg font-semibold">Report</h2>
          <p className="text-sm text-muted-foreground">
            {plural(report.scored, 'payout')} scored under {report.policy_version}, from {plural(report.rows_in_file, 'row')} in the file.
          </p>
        </div>
        <Button variant="outline" onClick={onDownload} disabled={downloading}>
          <Download className="size-4" aria-hidden /> {downloading ? 'Preparing…' : 'Download every row'}
        </Button>
      </div>

      {report.approved_what_a_person_rejected > 0 && (
        <div className="flex items-start gap-3 rounded-xl border border-danger bg-danger-soft px-4 py-3 text-sm text-danger-ink" role="alert">
          <AlertTriangle className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span>
            <span className="font-semibold">The product would have approved {plural(report.approved_what_a_person_rejected, 'payout')} your reviewers rejected.</span>{' '}
            They're listed first under Looser, with the checks that passed. Review them before trusting auto-clear.
          </span>
        </div>
      )}

      <div className="grid grid-cols-3 gap-4">
        <Stat label="Agree" value={report.agreed} detail={`${report.agreement_percent} of scored payouts`} tone="success" />
        <Stat label="Stricter" value={report.stricter} detail="The product would have held or rejected more" tone="attention" />
        <Stat label="Looser" value={report.looser} detail="The product would have let through what a person stopped" tone={report.looser ? 'danger' : undefined} />
      </div>

      <Card className="gap-4 p-6">
        <div className="flex items-start justify-between gap-6">
          <div>
            <h3 className="text-base font-semibold">Workload</h3>
            <p className="text-sm text-muted-foreground">If auto-clear had been on under today's policy.</p>
          </div>
          <div className="flex items-start gap-6">
            {/* The one figure here that is the operator's guess, so it sits beside the result it drives. */}
            <label className="flex flex-col gap-1 rounded-lg border border-dashed px-3 py-2 text-xs text-muted-foreground">
              <span><span className="font-medium text-foreground">Assumption</span> · editable</span>
              <span className="flex items-center gap-2">
                <Input className="h-7 w-16" type="number" min={1} max={480} step="any" aria-label="Minutes per case (assumption)"
                  value={minutes} onChange={(e) => setMinutes(Number(e.target.value))} aria-invalid={!validMinutes} />
                minutes per case
              </span>
            </label>
            <div className="text-right">
              <p className="text-3xl font-semibold tabular-nums">{hours} h</p>
              <p className="text-xs text-muted-foreground">reviewer time saved</p>
            </div>
          </div>
        </div>
        <WorkloadBar label="Before" total={w.cases} part={w.cases} detail={`${plural(w.cases, 'case')} for a person`} />
        <WorkloadBar label="After" total={w.cases} part={w.needs_person}
          detail={`${plural(w.needs_person, 'case')} for a person, ${w.would_clear} cleared`} />
        <p className="rounded-md bg-muted px-3 py-2 text-sm">
          <span className="font-medium">How: </span>
          {w.cleared_agreed} cases cleared that your reviewers also approved × {validMinutes ? minutes : '?'} minutes per case ÷ 60 = {hours} hours.
        </p>
      </Card>

      <Card className="gap-0 p-0">
        <div className="flex flex-col gap-1 border-b px-5 pt-4 pb-3">
          <p className="text-sm font-medium">Disagreements are not errors. Mark which side was right.</p>
          <p className="text-xs text-muted-foreground" aria-live="polite">
            Reviewer right: <span className="font-medium text-foreground tabular-nums">{reviewerRight}</span>
            {' · '}Product right: <span className="font-medium text-foreground tabular-nums">{productRight}</span>
            {' · '}Not marked: <span className="font-medium text-foreground tabular-nums">{all.length - reviewerRight - productRight}</span>
            {' '}(saved in this browser)
          </p>
        </div>
        <div className="flex items-center justify-between gap-4 border-b px-5 py-3">
          <h3 className="text-base font-semibold">Disagreements</h3>
          <div className="flex gap-1" role="tablist" aria-label="Disagreements">
            {(['looser', 'stricter'] as const).map((t) => (
              <button key={t} type="button" role="tab" aria-selected={tab === t} onClick={() => setTab(t)}
                className={cn('rounded-md px-3 py-1 text-sm font-medium', tab === t ? 'bg-brand-soft text-brand-ink' : 'text-muted-foreground hover:bg-muted')}>
                {t === 'looser' ? `Looser (${report.looser})` : `Stricter (${report.stricter})`}
              </button>
            ))}
          </div>
        </div>
        {rows.length === 0
          ? <p className="px-5 py-10 text-center text-sm text-muted-foreground">None. {tab === 'looser' ? 'The product was never looser than your reviewers.' : 'The product was never stricter than your reviewers.'}</p>
          : <DisagreementTable rows={rows} verdicts={verdicts} onMark={mark} />}
        {report.truncated && <p className="border-t px-5 py-2 text-xs text-muted-foreground">Lists show the first 1,000. The download has every row.</p>}
      </Card>

      <FileIssues report={report} />

      <Card className="gap-2 p-6">
        <h3 className="text-base font-semibold">Assumptions</h3>
        <ul className="flex list-disc flex-col gap-1 pl-5 text-sm text-muted-foreground">
          {report.assumptions.map((a) => <li key={a}>{a}</li>)}
        </ul>
      </Card>
    </div>
  )
}

// Widths in twentieths, written out so Tailwind generates each class.
const BAR_WIDTHS = [
  'w-0', 'w-1/20', 'w-2/20', 'w-3/20', 'w-4/20', 'w-5/20', 'w-6/20', 'w-7/20', 'w-8/20', 'w-9/20', 'w-10/20',
  'w-11/20', 'w-12/20', 'w-13/20', 'w-14/20', 'w-15/20', 'w-16/20', 'w-17/20', 'w-18/20', 'w-19/20', 'w-full',
]

function WorkloadBar({ label, total, part, detail }: { label: string; total: number; part: number; detail: string }) {
  const twentieths = total ? Math.max(part > 0 ? 1 : 0, Math.round((part / total) * 20)) : 0
  return (
    <div className="flex items-center gap-3 text-sm">
      <span className="w-16 shrink-0 font-medium">{label}</span>
      <div className="h-3 flex-1 rounded-md bg-muted" role="img" aria-label={`${label}: ${detail}`}>
        <div className={cn('h-3 rounded-md bg-attention', BAR_WIDTHS[twentieths])} />
      </div>
      <span className="w-72 shrink-0 text-muted-foreground tabular-nums">{detail}</span>
    </div>
  )
}

function DisagreementTable({ rows, verdicts, onMark }: {
  rows: BacktestDisagreement[]; verdicts: Record<number, Verdict>; onMark: (row: number, v: Verdict) => void
}) {
  return (
    <div className="max-h-128 overflow-auto" tabIndex={0} role="region" aria-label="Disagreements table">
      <Table>
        <TableHeader className="sticky top-0 bg-card">
          <TableRow>
            <TableHead className="w-16">Row</TableHead>
            <TableHead>Withdrawal</TableHead>
            <TableHead className="text-right">Amount</TableHead>
            <TableHead>Reviewer decided</TableHead>
            <TableHead>Product</TableHead>
            <TableHead>Why</TableHead>
            <TableHead>Who was right</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((d) => (
            <TableRow key={d.row} className="align-top">
              <TableCell className="text-muted-foreground tabular-nums">{d.row}</TableCell>
              <TableCell>
                <p className="font-medium">{d.withdrawal_id}</p>
                <p className="text-xs text-muted-foreground" title={exactTime(d.requested_at)}>{d.customer_id}</p>
              </TableCell>
              <TableCell className="text-right tabular-nums">{usd(d.amount_cents)}</TableCell>
              <TableCell>
                <RecommendationPill outcome={d.reviewer_decision} />
                <p className="mt-1 text-xs text-muted-foreground">“{d.reviewer_word}”{d.reviewer ? `, ${d.reviewer}` : ''}</p>
              </TableCell>
              <TableCell><RecommendationPill outcome={d.recommendation} /></TableCell>
              <TableCell className="max-w-md whitespace-normal">
                {d.reasons.length === 0
                  ? <span className="text-sm text-muted-foreground">Every check passed.</span>
                  : <ul className="flex flex-col gap-1">
                    {d.reasons.map((r, i) => (
                      <li key={i} className="flex items-start gap-1.5 text-sm">
                        {r.hard_stop && <Lock className="mt-0.5 size-3.5 shrink-0 text-danger-ink" aria-label="Hard stop" />}
                        <span>{r.message}</span>
                      </li>
                    ))}
                  </ul>}
              </TableCell>
              <TableCell>
                <div className="flex flex-col gap-1" role="group" aria-label={`Who was right on row ${d.row}`}>
                  {(['reviewer', 'product'] as const).map((v) => (
                    <button key={v} type="button" aria-pressed={verdicts[d.row] === v} onClick={() => onMark(d.row, v)}
                      className={cn('rounded-md border px-2 py-0.5 text-xs font-medium whitespace-nowrap focus-visible:outline-2 focus-visible:outline-ring',
                        verdicts[d.row] === v ? 'border-brand bg-brand-soft text-brand-ink' : 'text-muted-foreground hover:bg-muted')}>
                      {v === 'reviewer' ? 'Reviewer right' : 'Product right'}
                    </button>
                  ))}
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function FileIssues({ report }: { report: BacktestReport }) {
  if (!report.bad_row_count && !report.not_scored_count && report.duplicates.length === 0) return null
  return (
    <Card className="gap-4 p-6">
      <div>
        <h3 className="text-base font-semibold">Rows not scored</h3>
        <p className="text-sm text-muted-foreground">None of these count as clean. Fix the file and run it again; nothing was kept.</p>
      </div>
      {report.bad_row_count > 0 && (
        <IssueList title={`${plural(report.bad_row_count, 'bad cell')}`} items={report.row_problems.map((p) => ({
          key: `${p.row}-${p.column}-${p.code}`, where: `Row ${p.row}${p.column ? `, ${p.column}` : ''}`, what: p.message,
        }))} />
      )}
      {report.not_scored_count > 0 && (
        <IssueList title={`${plural(report.not_scored_count, 'row')} that can't be judged fairly`} items={report.not_scored.map((n) => ({
          key: `${n.row}`, where: `Row ${n.row}, ${n.withdrawal_id}`, what: n.message, tag: NOT_SCORED_WORDS[n.code],
        }))} />
      )}
      {report.duplicates.length > 0 && (
        <IssueList title={`${plural(report.duplicates.length, 'withdrawal')} listed more than once, scored once`} items={report.duplicates.map((d) => ({
          key: d.withdrawal_id, where: d.withdrawal_id, what: `Rows ${d.rows.join(', ')}.${d.conflicting ? ' The copies differ; the first was used.' : ''}`,
        }))} />
      )}
    </Card>
  )
}

function IssueList({ title, items }: { title: string; items: { key: string; where: string; what: string; tag?: string }[] }) {
  return (
    <div className="flex flex-col gap-1.5">
      <h4 className="text-sm font-medium">{title}</h4>
      <ul className="flex max-h-56 flex-col overflow-auto rounded-lg border text-sm" tabIndex={0} aria-label={title}>
        {items.map((i) => (
          <li key={i.key} className="flex items-start gap-3 border-t px-3 py-2 first:border-t-0">
            <span className="w-56 shrink-0 font-medium">{i.where}</span>
            <span className="flex-1 text-muted-foreground">{i.what}</span>
            {i.tag && <Pill tone="neutral">{i.tag}</Pill>}
          </li>
        ))}
      </ul>
    </div>
  )
}

// --- Declines and chargebacks (reconciliation) ---

function ReconciliationBacktest() {
  const [declines, setDeclines] = useState<{ file: File; columns: BacktestColumns } | null>(null)
  const [tracker, setTracker] = useState<{ file: File; columns: BacktestColumns } | null>(null)
  const [options, setOptions] = useState<ReconcileOptions>({
    decline_columns: {}, tracker_columns: {}, statuses: {}, amount_unit: 'dollars', minutes_per_row: 4,
  })
  const inspect = useMutation({
    mutationFn: async ({ file, kind }: { file: File; kind: 'declines' | 'tracker' }) =>
      ({ kind, file, columns: await uploadJSON<BacktestColumns>(`/ops/backtests/columns?kind=${kind}`, { file }) }),
    onSuccess: ({ kind, file, columns }) => {
      run.reset()
      if (kind === 'declines') {
        setDeclines({ file, columns })
        setOptions((o) => ({ ...o, decline_columns: columns.suggested }))
      } else {
        setTracker({ file, columns })
        setOptions((o) => ({ ...o, tracker_columns: columns.suggested, statuses: suggestedWords(columns) as ReconcileOptions['statuses'] }))
      }
    },
  })
  const useSample = useMutation({
    mutationFn: async () => {
      await inspect.mutateAsync({ file: await sampleFile('declines.csv'), kind: 'declines' })
      await inspect.mutateAsync({ file: await sampleFile('tracker.csv'), kind: 'tracker' })
    },
  })
  const run = useMutation({
    mutationFn: () => uploadJSON<ReconcileReport>('/ops/backtests/reconciliation', { declines: declines!.file, tracker: tracker!.file, options }),
  })
  const setColumn = (which: 'decline_columns' | 'tracker_columns', field: string, v: string) => {
    const next = { ...options[which] }
    if (v) next[field] = v
    else delete next[field]
    setOptions({ ...options, [which]: next })
  }

  return (
    <>
      <Card className="gap-4 p-6">
        <div className="flex items-start justify-between gap-6">
          <div>
            <h2 className="text-base font-semibold">1. The processor's decline report and your tracker</h2>
            <p className="text-sm text-muted-foreground">Each decline is matched to a deposit on file by its reference and amount, then checked against your tracker.</p>
          </div>
          <Button variant="outline" size="sm" onClick={() => useSample.mutate()} disabled={useSample.isPending}>
            <FileSpreadsheet className="size-4" aria-hidden /> Try the sample files
          </Button>
        </div>
        <div className="flex gap-4">
          <DropZone label="Drop the decline report" hint="Declines and chargebacks, one per row" file={declines?.file ?? null}
            onFile={(file) => inspect.mutate({ file, kind: 'declines' })} />
          <DropZone label="Drop your chargeback tracker" hint="The spreadsheet your team updates" file={tracker?.file ?? null}
            onFile={(file) => inspect.mutate({ file, kind: 'tracker' })} />
        </div>
        <NothingSaved />
        {inspect.error && <Problems error={inspect.error} />}
      </Card>

      {declines && tracker && (
        <Card className="gap-5 p-6">
          <h2 className="text-base font-semibold">2. Map the columns</h2>
          <div className="grid grid-cols-2 gap-8">
            <div className="flex flex-col gap-2.5">
              <h3 className="text-sm font-semibold">Decline report</h3>
              {[...declines.columns.required, ...declines.columns.optional].map((field) => (
                <MappingRow key={field} field={field} required={declines.columns.required.includes(field)} columns={declines.columns}
                  value={options.decline_columns[field]} onChange={(v) => setColumn('decline_columns', field, v)} />
              ))}
              <LabeledField label="Amounts are in">
                <Choice className="w-56" label="Amount unit" value={options.amount_unit}
                  onChange={(v) => setOptions({ ...options, amount_unit: v as 'dollars' | 'cents' })}
                  options={[{ value: 'dollars', label: 'Dollars ($1,234.50)' }, { value: 'cents', label: 'Cents (123450)' }]} />
              </LabeledField>
            </div>
            <div className="flex flex-col gap-2.5">
              <h3 className="text-sm font-semibold">Tracker</h3>
              {[...tracker.columns.required, ...tracker.columns.optional].map((field) => (
                <MappingRow key={field} field={field} required={tracker.columns.required.includes(field)} columns={tracker.columns}
                  value={options.tracker_columns[field]} onChange={(v) => setColumn('tracker_columns', field, v)} />
              ))}
              <h3 className="mt-2 text-sm font-semibold">What each tracker status means</h3>
              <WordMapping columns={tracker.columns} mapping={options.statuses} setMapping={(statuses) => setOptions({ ...options, statuses: statuses as ReconcileOptions['statuses'] })} />
              <LabeledField label="Minutes per row">
                <Input className="w-24" type="number" min={1} max={480} aria-label="Minutes per row" value={options.minutes_per_row}
                  onChange={(e) => setOptions({ ...options, minutes_per_row: Number(e.target.value) })} />
                <span className="text-xs text-muted-foreground">To look up and update one row today.</span>
              </LabeledField>
            </div>
          </div>
          <div className="flex items-center gap-3">
            <Button onClick={() => run.mutate()} disabled={run.isPending}>
              <Play className="size-4" aria-hidden /> {run.isPending ? 'Matching…' : 'Run backtest'}
            </Button>
          </div>
          {run.error && <Problems error={run.error} />}
        </Card>
      )}

      {run.data && <ReconcileResult report={run.data} />}
    </>
  )
}

function ReconcileResult({ report }: { report: ReconcileReport }) {
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h2 className="text-lg font-semibold">Report</h2>
        <p className="text-sm text-muted-foreground">
          {plural(report.decline_rows, 'decline row')} and {plural(report.tracker_rows, 'tracker row')}. Each decline is counted once, in one bucket.
        </p>
      </div>
      <div className="grid grid-cols-4 gap-4">
        <Stat label="Matched" value={report.matched} detail="Matched automatically; a case would open" tone="success" />
        <Stat label="Already resolved" value={report.already_resolved} detail="Closed in your tracker" />
        <Stat label="Unmatched" value={report.unmatched} detail="Need a person to find the deposit" tone={report.unmatched ? 'attention' : undefined} />
        <Stat label="Tracker only" value={report.tracker_only} detail="In the tracker, not in this report" />
      </div>
      <Card className="gap-3 p-6">
        <div className="flex items-start justify-between gap-6">
          <div>
            <h3 className="text-base font-semibold">Time saved</h3>
            <p className="text-sm text-muted-foreground">The lookups and tracker updates matching does for you.</p>
          </div>
          <p className="text-3xl font-semibold tabular-nums">{report.hours_saved} h</p>
        </div>
        <p className="rounded-md bg-muted px-3 py-2 text-sm"><span className="font-medium">How: </span>{report.formula}. Minutes per row is your own figure.</p>
      </Card>
      {report.unmatched_rows.length > 0 && (
        <Card className="gap-3 p-6">
          <h3 className="text-base font-semibold">Unmatched</h3>
          <IssueList title={plural(report.unmatched, 'decline')} items={report.unmatched_rows.map((u) => ({
            key: `${u.row}`, where: `Row ${u.row}, ${u.reference}`, what: `${usd(u.amount_cents)}. ${u.message}`, tag: UNMATCHED_WORDS[u.code],
          }))} />
        </Card>
      )}
      {(report.bad_row_count > 0 || report.tracker_only_rows.length > 0 || report.duplicate_declines.length > 0) && (
        <Card className="gap-4 p-6">
          <h3 className="text-base font-semibold">Other rows</h3>
          {report.tracker_only_rows.length > 0 && (
            <IssueList title="In the tracker only" items={report.tracker_only_rows.map((t) => ({ key: `t${t.row}`, where: `Row ${t.row}, ${t.reference}`, what: `Status “${t.status}”.` }))} />
          )}
          {report.duplicate_declines.length > 0 && (
            <IssueList title="Declines listed more than once, counted once" items={report.duplicate_declines.map((d) => ({ key: d.withdrawal_id, where: d.withdrawal_id, what: `Rows ${d.rows.join(', ')}.` }))} />
          )}
          {report.bad_row_count > 0 && (
            <IssueList title={plural(report.bad_row_count, 'bad cell')} items={report.row_problems.map((p) => ({
              key: `${p.file}-${p.row}-${p.column}`, where: `${p.file === 'declines' ? 'Decline report' : 'Tracker'}, row ${p.row}`, what: p.message,
            }))} />
          )}
        </Card>
      )}
    </div>
  )
}
