// Customer message wording, owned by the operator: each template is a published version with a
// note, like a procedure. Drafts record the version they were written from.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Mail } from 'lucide-react'
import { useState } from 'react'
import { api, ApiError, currentUser } from '@/api/client'
import { ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { TEMPLATE_WORDS, type MessageTemplate, type MessageTemplates } from '@/lib/documents'
import { exactTime } from '@/lib/format'
import { cn } from '@/lib/utils'

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'Publishing failed.'
}

export function MessageTemplatesSection() {
  const { data, error, isPending } = useQuery({ queryKey: ['message-templates'], queryFn: () => api<MessageTemplates>('GET', '/message-templates') })
  const [selected, setSelected] = useState('document_request')
  if (isPending) return <Card><SkeletonRows rows={4} /></Card>
  if (error) return <Card><ErrorState error={error} /></Card>
  const current = data.current.find((t) => t.template === selected) ?? data.current[0]
  const history = data.history.filter((t) => t.template === current.template)
  return (
    <section className="flex flex-col gap-3" aria-labelledby="templates-title">
      <div>
        <h2 id="templates-title" className="flex items-center gap-2 text-lg font-semibold"><Mail className="size-4" aria-hidden /> Customer messages</h2>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Wording for document requests, reminders and follow-ups. Nothing is sent until a person presses send.
        </p>
      </div>
      <div className="flex gap-1" role="tablist" aria-label="Which template">
        {data.current.map((t) => (
          <button key={t.template} role="tab" aria-selected={t.template === current.template} onClick={() => setSelected(t.template)}
            className={t.template === current.template ? 'rounded-md bg-brand-soft px-3 py-1.5 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-muted'}>
            {TEMPLATE_WORDS[t.template]}
          </button>
        ))}
      </div>
      <div className="grid grid-cols-5 items-start gap-4">
        <TemplateEditor key={`${current.template}-${current.version}`} t={current} placeholders={data.placeholders[current.template] ?? []} />
        <Card className="col-span-2 gap-2 p-4 text-sm">
          <h3 className="font-semibold">Versions</h3>
          <ul className="flex flex-col gap-2">
            {history.map((h) => (
              <li key={h.version} className={cn('border-b pb-2 last:border-b-0', h.version === current.version && 'font-medium')}>
                <span className="flex items-center justify-between gap-2">
                  <span>v{h.version}{h.version === current.version && <> <Pill tone="success">In force</Pill></>}</span>
                  {h.published_at && <span className="text-xs text-muted-foreground">{exactTime(h.published_at)}</span>}
                </span>
                <span className="block text-xs font-normal text-muted-foreground">{h.published_by}{h.note && ` · ${h.note}`}</span>
              </li>
            ))}
            {history.length === 0 && <li className="text-muted-foreground">Only the built-in wording so far.</li>}
          </ul>
        </Card>
      </div>
    </section>
  )
}

function TemplateEditor({ t, placeholders }: { t: MessageTemplate; placeholders: string[] }) {
  const queryClient = useQueryClient()
  const canPublish = currentUser().role === 'ops_admin'
  const [subject, setSubject] = useState(t.subject)
  const [body, setBody] = useState(t.body)
  const [note, setNote] = useState('')
  const publish = useMutation({
    mutationFn: () => api('POST', '/message-templates', { template: t.template, based_on_version: t.version, subject, body, note: note.trim() }),
    onSuccess: () => { setNote(''); queryClient.invalidateQueries({ queryKey: ['message-templates'] }) },
  })
  const changed = subject !== t.subject || body !== t.body
  return (
    <Card className="col-span-3 gap-3 p-4">
      <p className="text-xs text-muted-foreground">
        {t.built_in ? 'Built-in wording (no version published yet)' : `v${t.version} by ${t.published_by}`}
      </p>
      <label className="text-sm font-medium" htmlFor="tpl-subject">Subject</label>
      <Input id="tpl-subject" value={subject} onChange={(e) => setSubject(e.target.value)} readOnly={!canPublish} />
      <label className="text-sm font-medium" htmlFor="tpl-body">Body</label>
      <Textarea id="tpl-body" className="font-mono text-xs" rows={10} value={body} onChange={(e) => setBody(e.target.value)} readOnly={!canPublish} />
      <p className="text-xs text-muted-foreground">
        Placeholders: {placeholders.map((p) => <code key={p} className="mr-1 rounded bg-muted px-1">{`{{${p}}}`}</code>)}
      </p>
      {canPublish && (
        <>
          <label className="text-sm font-medium" htmlFor="tpl-note">What changed, and why</label>
          <Input id="tpl-note" value={note} onChange={(e) => setNote(e.target.value)} placeholder="e.g. Legal asked for the formal greeting" />
          <div className="flex items-center gap-2">
            <Button disabled={!changed || !note.trim() || publish.isPending} onClick={() => publish.mutate()}>Publish v{t.version + 1}</Button>
            <span className="text-xs text-muted-foreground">{!changed ? 'Edit the wording to publish.' : !note.trim() ? 'Add a note to publish.' : 'Ready.'}</span>
          </div>
        </>
      )}
      {publish.error && <p className="text-sm text-danger-ink" role="alert">{problemText(publish.error)}</p>}
    </Card>
  )
}
