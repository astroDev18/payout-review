import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Lock, SlidersHorizontal } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { Link } from 'react-router'
import {
  api, ApiError, currentUser, type PolicyComparison, type PolicyHistory, type PolicyVersion, type ThresholdField,
} from '@/api/client'
import { ErrorState, SkeletonRows } from '@/components/states'
import { Pill, RecommendationPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { exactTime, thresholdValue, usd, versionName } from '@/lib/format'

// Settings > Rules: the thresholds the checks run under, who changed them and why, and (for ops)
// publishing a new version after seeing which recent cases it would flip.
export function RulesPage() {
  const { data, error, isPending } = useQuery({
    queryKey: ['policies'],
    queryFn: () => api<PolicyHistory>('GET', '/policies'),
  })
  const [editing, setEditing] = useState(false)
  const canPublish = currentUser().role === 'ops_admin'

  return (
    <div className="flex flex-col gap-6 pt-2">
      <div className="flex items-start justify-between gap-6">
        <div>
          <h1 className="text-3xl font-semibold tracking-tight">Rules</h1>
          <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
            The limits the withdrawal checks use. Each change is a new, permanent version.
          </p>
        </div>
        {canPublish && data && !editing && (
          <Button onClick={() => setEditing(true)}><SlidersHorizontal className="size-4" aria-hidden /> Change thresholds</Button>
        )}
      </div>

      <div className="flex items-center gap-2 rounded-xl border bg-card px-4 py-3 text-sm text-muted-foreground">
        <Lock className="size-4 shrink-0 text-danger-ink" aria-hidden />
        <span>
          <span className="font-medium text-foreground">Hard stops are fixed in code.</span> Identity not verified, account
          standing, unrecognized statuses and chargebacks always block approval; no version can switch them off.
        </span>
      </div>

      {isPending ? <Card><SkeletonRows /></Card>
        : error ? <Card><ErrorState error={error} /></Card>
          : editing ? <PublishForm history={data} onDone={() => setEditing(false)} />
            : <Current history={data} />}
    </div>
  )
}

function groupFields(fields: ThresholdField[]): [string, ThresholdField[]][] {
  const groups = new Map<string, ThresholdField[]>()
  for (const field of fields) groups.set(field.group, [...(groups.get(field.group) ?? []), field])
  return [...groups.entries()]
}

function Current({ history }: { history: PolicyHistory }) {
  const active = history.active
  return (
    <div className="grid grid-cols-3 items-start gap-4">
      <div className="col-span-2 flex flex-col gap-4">
        <Card className="gap-4 p-6">
          <div className="flex items-start justify-between gap-4">
            <div>
              <p className="text-xs font-medium tracking-wide text-muted-foreground uppercase">In force</p>
              <h2 className="mt-1 text-lg font-semibold">{versionName(active.label)}</h2>
              <p className="text-sm text-muted-foreground">
                {active.built_in ? 'The thresholds the service ships with. They apply until ops publishes a version.'
                  : `Published by ${active.published_by}, ${exactTime(active.published_at!)}.`}
              </p>
            </div>
            <Pill tone="neutral">{active.label}</Pill>
          </div>
          {active.note && <p className="rounded-md bg-muted px-3 py-2 text-sm">“{active.note}”</p>}
          <div className="grid grid-cols-2 gap-4">
            {groupFields(history.fields).map(([group, fields]) => (
              <div key={group} className="flex flex-col gap-2 rounded-lg border p-4">
                <h3 className="text-sm font-semibold">{group}</h3>
                <dl className="flex flex-col gap-1.5 text-sm">
                  {fields.map((f) => (
                    <div key={f.name} className="flex justify-between gap-4">
                      <dt className="text-muted-foreground">{f.label}</dt>
                      <dd className="font-medium whitespace-nowrap">{thresholdValue(active.thresholds[f.name], f.unit)}</dd>
                    </div>
                  ))}
                </dl>
              </div>
            ))}
          </div>
        </Card>
        <AutonomyCard version={active} />
      </div>
      <VersionHistory history={history} />
    </div>
  )
}

function AutonomyCard({ version }: { version: PolicyVersion }) {
  const a = version.autonomy
  const row = (label: string, detail: string, on: boolean, tone: 'attention' | 'danger' = 'attention') => (
    <div className="flex items-start justify-between gap-4 border-t py-3 first:border-t-0 first:pt-0">
      <div>
        <p className="text-sm font-medium">{label}</p>
        <p className="text-sm text-muted-foreground">{detail}</p>
      </div>
      <Pill tone={on ? tone : 'neutral'}>{on ? 'On' : 'Off'}</Pill>
    </div>
  )
  return (
    <Card className="gap-3 p-6">
      <div>
        <h2 className="text-base font-semibold">Automation</h2>
        <p className="text-sm text-muted-foreground">A person decides every case unless a version turns these on. Hard stops and rejections always stay with a person.</p>
      </div>
      <div className="flex flex-col">
        {row('Auto-hold (level 2)', 'Rules pause suspicious cases without waiting for a reviewer.', a.auto_hold)}
        {row('Auto-clear (level 3)', a.auto_clear
          ? `Clean cases up to ${usd(a.auto_clear_max_cents)} each, ${usd(a.auto_clear_daily_cents)} a day. Signed by ${a.signed_by}.`
          : 'Rules approve cases that pass every check, under caps the risk lead signs.', a.auto_clear)}
        {row('Kill switch', 'Stops levels 2 and 3 at once.', a.paused, 'danger')}
      </div>
    </Card>
  )
}

function changeLine(change: { field: string; from: unknown; to: unknown }, fields: ThresholdField[]) {
  const field = fields.find((f) => f.name === change.field)
  if (field) return `${field.label}: ${thresholdValue(Number(change.from), field.unit)} → ${thresholdValue(Number(change.to), field.unit)}`
  const words: Record<string, string> = {
    'autonomy.auto_hold': 'Auto-hold', 'autonomy.auto_clear': 'Auto-clear', 'autonomy.paused': 'Kill switch',
    'autonomy.auto_clear_max_cents': 'Auto-clear cap per case', 'autonomy.auto_clear_daily_cents': 'Auto-clear cap per day',
  }
  const show = (v: unknown) => (typeof v === 'boolean' ? (v ? 'on' : 'off') : change.field.endsWith('_cents') ? usd(Number(v)) : String(v))
  return `${words[change.field] ?? change.field}: ${show(change.from)} → ${show(change.to)}`
}

function VersionHistory({ history }: { history: PolicyHistory }) {
  return (
    <Card className="gap-4 p-6">
      <h2 className="text-base font-semibold">History</h2>
      <ol className="flex flex-col gap-4">
        {history.versions.map((v) => (
          <li key={v.label} className="flex flex-col gap-1 border-t pt-4 text-sm first:border-t-0 first:pt-0">
            <div className="flex items-center justify-between gap-2">
              <span className="font-medium">{versionName(v.label)}</span>
              {v.label === history.active.label && <Pill tone="success">In force</Pill>}
            </div>
            {v.built_in ? <p className="text-muted-foreground">Shipped with the service.</p> : (
              <>
                <p className="text-xs text-muted-foreground">{v.published_by} · {exactTime(v.published_at!)}</p>
                {v.note && <p>“{v.note}”</p>}
                <ul className="flex flex-col gap-0.5 text-muted-foreground">
                  {v.changes.map((c) => <li key={c.field}>{changeLine(c, history.fields)}</li>)}
                </ul>
              </>
            )}
          </li>
        ))}
      </ol>
    </Card>
  )
}

type Draft = { values: Record<string, string>; note: string; autoHold: boolean; autoClear: boolean; maxDollars: string; dailyDollars: string; paused: boolean; sign: boolean }

function draftOf(active: PolicyVersion, fields: ThresholdField[]): Draft {
  const values: Record<string, string> = {}
  for (const f of fields) {
    const v = active.thresholds[f.name]
    values[f.name] = f.unit === 'cents' ? String(v / 100) : String(v)
  }
  const a = active.autonomy
  return {
    values, note: '', autoHold: a.auto_hold, autoClear: a.auto_clear, paused: a.paused, sign: false,
    maxDollars: String(a.auto_clear_max_cents / 100), dailyDollars: String(a.auto_clear_daily_cents / 100),
  }
}

// Dollars typed by a person, as whole cents; anything unparseable is sent as-is for the API to name.
const cents = (dollars: string) => Math.round(Number(dollars) * 100)

function bodyOf(history: PolicyHistory, draft: Draft) {
  const thresholds: Record<string, number> = {}
  for (const f of history.fields) {
    const raw = draft.values[f.name]
    thresholds[f.name] = f.unit === 'cents' ? cents(raw) : Number(raw)
  }
  return {
    case_type: history.case_type, based_on_version: history.active.version, note: draft.note, thresholds,
    autonomy: {
      auto_hold: draft.autoHold, auto_clear: draft.autoClear, paused: draft.paused, sign: draft.sign,
      auto_clear_max_cents: cents(draft.maxDollars), auto_clear_daily_cents: cents(draft.dailyDollars),
    },
  }
}

function problemFor(error: unknown, field: string): string | undefined {
  return error instanceof ApiError ? error.problems.find((p) => p.field === field)?.message : undefined
}

function PublishForm({ history, onDone }: { history: PolicyHistory; onDone: () => void }) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState(() => draftOf(history.active, history.fields))
  const set = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }))
  const preview = useMutation({ mutationFn: () => api<PolicyComparison>('POST', '/policies/preview', bodyOf(history, draft)) })
  const publish = useMutation({
    mutationFn: () => api<PolicyVersion>('POST', '/policies', bodyOf(history, draft)),
    onSuccess: async () => {
      await queryClient.invalidateQueries()
      onDone()
    },
  })
  const error = publish.error ?? preview.error
  const next = history.active.version + 1
  const generalProblems = error instanceof ApiError
    ? error.problems.filter((p) => !p.field.startsWith('thresholds.') && p.field !== 'note')
    : []

  return (
    <div className="grid grid-cols-3 items-start gap-4">
      <div className="col-span-2 flex flex-col gap-4">
        <Card className="gap-5 p-6">
          <div>
            <h2 className="text-lg font-semibold">New version: Version {next}</h2>
            <p className="text-sm text-muted-foreground">Starts from {versionName(history.active.label).toLowerCase()}. Preview the effect on recent cases before you publish.</p>
          </div>
          {groupFields(history.fields).map(([group, fields]) => (
            <fieldset key={group} className="flex flex-col gap-3">
              <legend className="mb-2 text-sm font-semibold">{group}</legend>
              <div className="grid grid-cols-2 gap-x-6 gap-y-3">
                {fields.map((f) => {
                  const problem = problemFor(error, `thresholds.${f.name}`)
                  const changed = draft.values[f.name] !== draftOf(history.active, history.fields).values[f.name]
                  return (
                    <label key={f.name} className="flex flex-col gap-1 text-sm">
                      <span className="flex items-center gap-2 font-medium">
                        {f.label}{changed && <Pill tone="attention">Changed</Pill>}
                      </span>
                      <div className="flex items-center gap-2">
                        {f.unit === 'cents' && <span className="text-muted-foreground">$</span>}
                        <Input
                          inputMode="numeric" value={draft.values[f.name]} aria-invalid={problem ? true : undefined}
                          onChange={(e) => set({ values: { ...draft.values, [f.name]: e.target.value } })}
                        />
                        <span className="w-16 shrink-0 text-xs text-muted-foreground">{f.unit === 'cents' ? 'dollars' : f.unit}</span>
                      </div>
                      {problem ? <span className="text-xs text-danger-ink">{problem}</span>
                        : <span className="text-xs text-muted-foreground">Allowed {thresholdValue(f.min, f.unit)} to {thresholdValue(f.max, f.unit)}</span>}
                    </label>
                  )
                })}
              </div>
            </fieldset>
          ))}
        </Card>

        <Card className="gap-4 p-6">
          <div>
            <h2 className="text-base font-semibold">Automation</h2>
            <p className="text-sm text-muted-foreground">Off unless you turn it on. Auto-clear needs caps and your signature.</p>
          </div>
          <Check checked={draft.autoHold} onChange={(v) => set({ autoHold: v })} label="Auto-hold (level 2)" detail="Pause suspicious cases without waiting for a reviewer." />
          <Check checked={draft.autoClear} onChange={(v) => set({ autoClear: v })} label="Auto-clear (level 3)" detail="Approve clean cases within the caps below. Hard stops never auto-clear." />
          {draft.autoClear && (
            <div className="ml-7 grid grid-cols-2 gap-4">
              <MoneyInput label="Cap per case" value={draft.maxDollars} onChange={(v) => set({ maxDollars: v })} problem={problemFor(error, 'autonomy.auto_clear_max_cents')} />
              <MoneyInput label="Cap per day" value={draft.dailyDollars} onChange={(v) => set({ dailyDollars: v })} problem={problemFor(error, 'autonomy.auto_clear_daily_cents')} />
              <div className="col-span-2">
                <Check checked={draft.sign} onChange={(v) => set({ sign: v })} label={`Sign this version as ${currentUser().label}`} detail="Level 3 needs a named signer; your name is recorded on the version." />
                {problemFor(error, 'autonomy.sign') && <p className="ml-7 text-xs text-danger-ink">{problemFor(error, 'autonomy.sign')}</p>}
              </div>
            </div>
          )}
          <Check checked={draft.paused} onChange={(v) => set({ paused: v })} label="Kill switch" detail="Stop levels 2 and 3 at once." />
        </Card>
      </div>

      <Card className="sticky top-6 gap-4 p-6">
        <h2 className="text-base font-semibold">Before you publish</h2>
        <Button variant="outline" onClick={() => preview.mutate()} disabled={preview.isPending}>
          {preview.isPending ? 'Checking recent cases…' : 'Preview the effect'}
        </Button>
        {preview.data && <Impact comparison={preview.data} />}
        <label className="flex flex-col gap-1.5 text-sm">
          <span className="font-medium">Why this change <span className="font-normal text-muted-foreground">(required)</span></span>
          <Textarea rows={3} value={draft.note} onChange={(e) => set({ note: e.target.value })} placeholder="What changed and why" aria-invalid={problemFor(error, 'note') ? true : undefined} />
          {problemFor(error, 'note') && <span className="text-xs text-danger-ink">{problemFor(error, 'note')}</span>}
        </label>
        <Button onClick={() => publish.mutate()} disabled={publish.isPending || draft.note.trim() === ''}>Publish Version {next}</Button>
        <Button variant="ghost" onClick={onDone}>Cancel</Button>
        {generalProblems.length > 0 && (
          <p className="rounded-md bg-danger-soft p-3 text-sm text-danger-ink" role="alert">{generalProblems.map((p) => p.message).join(' ')}</p>
        )}
      </Card>
    </div>
  )
}

function Check({ checked, onChange, label, detail }: { checked: boolean; onChange: (v: boolean) => void; label: string; detail: string }) {
  return (
    <label className="flex items-start gap-3 text-sm">
      <input type="checkbox" className="mt-0.5 size-4 accent-primary" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>
        <span className="font-medium">{label}</span>
        <span className="block text-muted-foreground">{detail}</span>
      </span>
    </label>
  )
}

function MoneyInput({ label, value, onChange, problem }: { label: string; value: string; onChange: (v: string) => void; problem?: string }) {
  return (
    <label className="flex flex-col gap-1 text-sm">
      <span className="font-medium">{label}</span>
      <div className="flex items-center gap-2">
        <span className="text-muted-foreground">$</span>
        <Input inputMode="decimal" value={value} onChange={(e) => onChange(e.target.value)} aria-invalid={problem ? true : undefined} />
      </div>
      {problem && <span className="text-xs text-danger-ink">{problem}</span>}
    </label>
  )
}

function Impact({ comparison }: { comparison: PolicyComparison }) {
  const stat = (label: string, value: number, tone: string, note: ReactNode) => (
    <div className="flex items-baseline justify-between gap-3 border-t py-2 first:border-t-0">
      <span className="text-sm"><span className="font-medium">{label}</span> <span className="text-muted-foreground">{note}</span></span>
      <span className={`text-2xl font-semibold tabular-nums ${tone}`}>{value}</span>
    </div>
  )
  return (
    <div className="flex flex-col gap-2">
      <p className="text-sm text-muted-foreground">
        The last {comparison.scored} withdrawals (up to {comparison.window_days} days), re-run on today's data under both versions:
      </p>
      <div className="flex flex-col rounded-lg border px-3 py-1">
        {stat('Looser', comparison.looser, comparison.looser > 0 ? 'text-danger-ink' : '', 'would clear more')}
        {stat('Stricter', comparison.stricter, comparison.stricter > 0 ? 'text-attention-ink' : '', 'would stop more')}
        {stat('Same', comparison.unchanged, '', 'no change')}
      </div>
      {comparison.flips.length > 0 && (
        <ul className="flex max-h-60 flex-col overflow-y-auto text-sm">
          {comparison.flips.map((f) => (
            <li key={f.case_id} className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-t py-1.5 first:border-t-0">
              <Link to={`/cases/${f.case_id}`} className="font-medium text-link hover:underline">{f.external_reference}</Link>
              <span className="flex shrink-0 items-center gap-1"><RecommendationPill outcome={f.from} />→<RecommendationPill outcome={f.to} /></span>
            </li>
          ))}
        </ul>
      )}
      {comparison.truncated && <p className="text-xs text-muted-foreground">Showing the first {comparison.flips.length}; looser ones are listed first.</p>}
    </div>
  )
}
