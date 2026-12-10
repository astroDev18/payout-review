import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { FileText, NotebookPen } from 'lucide-react'
import { useState, type ChangeEvent } from 'react'
import {
  api, ApiError, currentUser, type CoverageRow, type Procedure, type ProcedureCoverage, type SOPSuggestion, type SOPSuggestions,
} from '@/api/client'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { ProcedureLines } from '@/components/procedure'
import { PROCEDURE_FIELDS } from '@/lib/procedure'
import { Pill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Textarea } from '@/components/ui/textarea'
import { exactTime, plural, agoPhrase } from '@/lib/format'
import { cn } from '@/lib/utils'
import { MessageTemplatesSection } from '@/pages/message-templates'

type FieldKey = (typeof PROCEDURE_FIELDS)[number]['key']
const FIELDS = PROCEDURE_FIELDS
const LIMIT = 400

// Settings > Procedures: for each reason a case can fail, what the reviewer checks and does.
// Reviewers see these on the case page; ops write them, or confirm them from an SOP.
export function ProceduresPage() {
  const { data, error, isPending } = useQuery({
    queryKey: ['procedures'],
    queryFn: () => api<ProcedureCoverage>('GET', '/procedures'),
  })
  const canPublish = currentUser().role === 'ops_admin'
  const [selected, setSelected] = useState<string | null>(null)
  const [importing, setImporting] = useState(false)
  const [prefill, setPrefill] = useState<Prefill | null>(null)
  const row = data?.reasons.find((r) => r.reason_code === selected) ?? data?.reasons[0]

  const useSuggestion = (s: SOPSuggestion, suggestedBy: string) => {
    setSelected(s.reason_code!)
    setPrefill({ reasonCode: s.reason_code!, whatToDo: s.excerpt.slice(0, LIMIT), suggestedBy, excerpt: s.excerpt })
    setImporting(false)
  }

  return (
    <div className="flex flex-col gap-6 pt-2">
      <div className="flex items-start justify-between gap-6">
        <div>
          <h1 className="text-3xl font-semibold tracking-tight">Procedures</h1>
          <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
            What a reviewer checks and does for each reason a case can fail. Shown on the case beside its reason.
          </p>
        </div>
        {canPublish && !importing && (
          <Button onClick={() => setImporting(true)}><FileText className="size-4" aria-hidden /> Import from an SOP</Button>
        )}
      </div>

      {isPending ? <Card><SkeletonRows /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <>
          {importing && <SOPImport onUse={useSuggestion} onClose={() => setImporting(false)} />}
          <CoverageSummary coverage={data} />
          <div className="grid grid-cols-5 items-start gap-4">
            <Card className="col-span-3 gap-0 p-0">
              <table className="w-full text-sm">
                <thead className="sticky top-0 bg-card">
                  <tr className="border-b text-left text-xs text-muted-foreground">
                    <th className="px-4 py-2.5 font-medium">Reason</th>
                    <th className="px-3 py-2.5 font-medium">Procedure</th>
                    <th className="px-3 py-2.5 text-right font-medium whitespace-nowrap">Open cases</th>
                  </tr>
                </thead>
                <tbody>
                  {data.reasons.map((r) => (
                    <tr
                      key={r.reason_code}
                      onClick={() => setSelected(r.reason_code)}
                      className={cn('cursor-pointer border-b last:border-b-0 hover:bg-muted', row?.reason_code === r.reason_code && 'bg-brand-soft hover:bg-brand-soft')}
                    >
                      <td className="px-4 py-2.5">
                        <button type="button" className="text-left font-medium focus-visible:outline-2 focus-visible:outline-ring" onClick={() => setSelected(r.reason_code)}>
                          {r.title}
                        </button>
                      </td>
                      <td className="px-3 py-2.5">
                        {r.procedure ? <Pill tone="success">Written · v{r.procedure.version}</Pill> : <Pill tone="attention" outline>No written procedure</Pill>}
                      </td>
                      <td className="px-3 py-2.5 text-right tabular-nums">{r.open_cases || '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Card>
            {row && (
              <Detail
                key={row.reason_code + (prefill?.reasonCode === row.reason_code ? '-prefill' : '')}
                row={row}
                canPublish={canPublish}
                prefill={prefill?.reasonCode === row.reason_code ? prefill : null}
                onPublished={() => setPrefill(null)}
              />
            )}
          </div>
          <MessageTemplatesSection />
        </>
      )}
    </div>
  )
}

function CoverageSummary({ coverage }: { coverage: ProcedureCoverage }) {
  const blocking = coverage.reasons.filter((r) => !r.procedure && r.open_cases > 0)
  return (
    <div className="grid grid-cols-3 gap-4">
      <Card className="gap-1 p-5">
        <span className="text-sm text-muted-foreground">Written</span>
        <span className="text-3xl font-semibold">{coverage.written}<span className="text-base font-normal text-muted-foreground"> of {coverage.written + coverage.missing}</span></span>
        <span className="text-xs text-muted-foreground">reasons have a procedure</span>
      </Card>
      <Card className="gap-1 p-5">
        <span className="text-sm text-muted-foreground">Missing, with open cases</span>
        <span className={cn('text-3xl font-semibold', blocking.length > 0 && 'text-attention-ink')}>{blocking.length}</span>
        <span className="text-xs text-muted-foreground">{blocking.length > 0 ? `${blocking[0].title} first: ${plural(blocking[0].open_cases, 'open case')}` : 'Every reason on an open case is covered'}</span>
      </Card>
      <Card className="gap-1 p-5">
        <span className="text-sm text-muted-foreground">Missing</span>
        <span className="text-3xl font-semibold">{coverage.missing}</span>
        <span className="text-xs text-muted-foreground">Reviewers see "No written procedure" on these</span>
      </Card>
    </div>
  )
}

type Prefill = { reasonCode: string; whatToDo: string; suggestedBy: string; excerpt: string }

function Detail({ row, canPublish, prefill, onPublished }: { row: CoverageRow; canPublish: boolean; prefill: Prefill | null; onPublished: () => void }) {
  const [editing, setEditing] = useState(prefill !== null)
  const { data: history } = useQuery({
    queryKey: ['procedures', row.reason_code],
    queryFn: () => api<Procedure[]>('GET', `/procedures/withdrawal/${row.reason_code}`),
  })
  const p = row.procedure
  return (
    <Card className="col-span-2 sticky top-6 gap-4 bg-tint p-6">
      <div className="flex items-start justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold">{row.title}</h2>
          <p className="text-xs text-muted-foreground">{p ? `Version ${p.version} · ${p.published_by} · ${agoPhrase(p.published_at)}` : 'No procedure written yet'}</p>
        </div>
        {canPublish && !editing && <Button variant="outline" size="sm" onClick={() => setEditing(true)}><NotebookPen className="size-4" aria-hidden />{p ? 'Edit' : 'Write'}</Button>}
      </div>
      {editing ? (
        <Editor row={row} prefill={prefill} onDone={() => { setEditing(false); onPublished() }} />
      ) : p ? (
        <ProcedureLines procedure={p} />
      ) : (
        <EmptyState title="No written procedure">Reviewers see this reason without guidance.{canPublish ? ' Write one, or import it from an SOP.' : ''}</EmptyState>
      )}
      {history && history.length > 1 && (
        <div className="flex flex-col gap-1 border-t pt-4 text-xs text-muted-foreground">
          <span className="font-medium text-foreground">Earlier versions</span>
          {history.slice(1).map((h) => <span key={h.id}>v{h.version} · {h.published_by} · {exactTime(h.published_at)} · “{h.note}”</span>)}
        </div>
      )}
    </Card>
  )
}

function Editor({ row, prefill, onDone }: { row: CoverageRow; prefill: Prefill | null; onDone: () => void }) {
  const queryClient = useQueryClient()
  const p = row.procedure
  const [values, setValues] = useState<Record<FieldKey, string>>({
    verify: p?.verify ?? '', where_to_look: p?.where_to_look ?? '',
    what_to_do: prefill?.whatToDo ?? p?.what_to_do ?? '', escalate_when: p?.escalate_when ?? '',
  })
  const [note, setNote] = useState(prefill ? 'Imported from the SOP' : '')
  const publish = useMutation({
    mutationFn: () => api<Procedure>('POST', '/procedures', {
      case_type: 'withdrawal', reason_code: row.reason_code, based_on_version: p?.version ?? 0, ...values, note,
      ...(prefill ? { from_suggestion: { suggested_by: prefill.suggestedBy, sop_excerpt: prefill.excerpt } } : {}),
    }),
    onSuccess: async () => {
      await queryClient.invalidateQueries()
      onDone()
    },
  })
  const problem = (field: string) => publish.error instanceof ApiError ? publish.error.problems.find((x) => x.field === field)?.message : undefined
  const other = publish.error instanceof ApiError ? publish.error.problems.filter((x) => !FIELDS.some((f) => f.key === x.field) && x.field !== 'note') : []
  return (
    <div className="flex flex-col gap-3">
      {prefill && (
        <p className="rounded-md bg-brand-soft px-3 py-2 text-xs text-brand-ink">
          From the SOP, suggested by {prefill.suggestedBy}. Check every line: publishing confirms it under your name.
        </p>
      )}
      {FIELDS.map((f) => (
        <label key={f.key} className="flex flex-col gap-1 text-sm">
          <span className="flex justify-between font-medium">{f.label}<span className={cn('font-normal text-muted-foreground', values[f.key].length > LIMIT && 'text-danger-ink')}>{values[f.key].length}/{LIMIT}</span></span>
          <Textarea rows={2} value={values[f.key]} onChange={(e) => setValues({ ...values, [f.key]: e.target.value })} aria-invalid={problem(f.key) ? true : undefined} />
          {problem(f.key) && <span className="text-xs text-danger-ink">{problem(f.key)}</span>}
        </label>
      ))}
      <label className="flex flex-col gap-1 text-sm">
        <span className="font-medium">Why this change <span className="font-normal text-muted-foreground">(required)</span></span>
        <Textarea rows={2} value={note} onChange={(e) => setNote(e.target.value)} />
      </label>
      <div className="flex gap-2">
        <Button onClick={() => publish.mutate()} disabled={publish.isPending || note.trim() === ''}>Publish version {(p?.version ?? 0) + 1}</Button>
        <Button variant="ghost" onClick={onDone}>Cancel</Button>
      </div>
      {other.length > 0 && <p className="rounded-md bg-danger-soft p-3 text-sm text-danger-ink" role="alert">{other.map((x) => x.message).join(' ')}</p>}
    </div>
  )
}

// Paste or open an SOP; each section comes back with the reason it seems to fit. Nothing is
// saved here: "Use" opens the editor, and only publishing (by a person) stores anything.
function SOPImport({ onUse, onClose }: { onUse: (s: SOPSuggestion, suggestedBy: string) => void; onClose: () => void }) {
  const [text, setText] = useState('')
  const suggest = useMutation({ mutationFn: () => api<SOPSuggestions>('POST', '/procedures/sop-suggestions', { text }) })
  const openFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0]
    if (file) setText(await file.text())
  }
  const result = suggest.data
  return (
    <Card className="gap-4 p-6">
      <div className="flex items-start justify-between gap-4">
        <div>
          <h2 className="text-base font-semibold">Import from an SOP</h2>
          <p className="text-sm text-muted-foreground">Paste the text or open a .txt or .md file. You'll see which section fits which reason; nothing is published until you confirm each one.</p>
        </div>
        <Button variant="ghost" size="sm" onClick={onClose}>Close</Button>
      </div>
      <Textarea rows={6} value={text} onChange={(e) => setText(e.target.value)} placeholder="# Chargebacks&#10;A deposit charged back means…" aria-label="SOP text" />
      <div className="flex items-center gap-3">
        <Button variant="outline" onClick={() => suggest.mutate()} disabled={suggest.isPending || text.trim() === ''}>
          {suggest.isPending ? 'Reading the SOP…' : 'Suggest mappings'}
        </Button>
        <label className="text-sm text-muted-foreground">
          <span className="sr-only">Open a file</span>
          <input type="file" accept=".txt,.md,text/plain,text/markdown" onChange={openFile} className="text-sm file:mr-2 file:rounded-md file:border file:bg-card file:px-2 file:py-1 file:text-sm" />
        </label>
      </div>
      {suggest.error && <ErrorState error={suggest.error} />}
      {result && (
        <div className="flex flex-col gap-2">
          <p className="text-sm text-muted-foreground">
            {result.matched} of {plural(result.sections.length, 'section')} matched a reason · suggested by {result.suggested_by === 'keyword-matcher' ? 'keyword matching' : result.suggested_by}
          </p>
          {result.notice && <p className="rounded-md bg-attention-soft px-3 py-2 text-sm text-attention-ink">{result.notice}</p>}
          <ul className="flex flex-col divide-y rounded-lg border">
            {result.sections.map((s) => (
              <li key={s.section_index} className="flex items-start justify-between gap-4 px-4 py-3 text-sm">
                <div className="min-w-0">
                  <p className="font-medium">{s.heading || `Section ${s.section_index + 1}`}</p>
                  <p className="line-clamp-2 text-muted-foreground">{s.excerpt}</p>
                  {s.why && <p className="mt-1 text-xs text-muted-foreground">{s.why}</p>}
                </div>
                {s.reason_code ? (
                  <Button variant="outline" size="sm" className="shrink-0" onClick={() => onUse(s, result.suggested_by)}>Use for “{s.title}”</Button>
                ) : <span className="shrink-0 text-xs text-muted-foreground">No matching reason</span>}
              </li>
            ))}
          </ul>
        </div>
      )}
    </Card>
  )
}
