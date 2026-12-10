// Document requests: asked for from a case, collected by the KYC vendor, checked line by line by a
// reviewer, and closed accepted or rejected. Documents stay at the vendor; we show its reference,
// its result, and a fresh link to look. Customer messages are drafts until a person sends them.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, CircleAlert, CloudOff, ExternalLink, FileCheck2, Mail, Paperclip, Send, Trash2 } from 'lucide-react'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { api, ApiError, currentUser } from '@/api/client'
import { Choice } from '@/components/choice'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill, StatusPill } from '@/components/status'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import {
  KIND_OPTIONS, kindWord, MESSAGE_WORDS, REASON_OPTIONS, reasonWord, VENDOR_RESULT_WORDS, WAITING_WORDS,
  type DocumentCheckLine, type DocumentItem, type DocumentLink, type DocumentQueue, type DocumentRequest,
  type DocumentRequested, type DocumentRequestPage, type DocumentResolvedPage, type DocumentTask, type OutboundMessage,
} from '@/lib/documents'
import { exactTime, statusWord, agoPhrase } from '@/lib/format'
import { cn } from '@/lib/utils'
import { Block, Fact } from '@/pages/processor-case'

function problemText(error: unknown) {
  return error instanceof ApiError ? error.problems.map((p) => p.message).join(' ') || error.message : 'That failed.'
}

const isReviewer = () => ['reviewer', 'finance_compliance'].includes(currentUser().role)
export const canRequestDocuments = () => ['reviewer', 'ops_admin', 'finance_compliance'].includes(currentUser().role)

function WaitingPill({ r }: { r: DocumentRequest }) {
  const tone = r.waiting_on === 'vendor' ? 'danger' : r.waiting_on === 'reviewer' ? 'attention' : 'neutral'
  return (
    <Pill tone={tone} outline={r.waiting_on === 'customer'}>
      {r.waiting_on === 'vendor' && <CloudOff className="size-3" aria-hidden />}
      {WAITING_WORDS[r.waiting_on]}
    </Pill>
  )
}

function Deadline({ r }: { r: DocumentRequest }) {
  if (!r.deadline) return <span className="text-muted-foreground">Starts when sent · {r.deadline_days} days</span>
  const left = new Date(r.deadline).getTime() - Date.now()
  const days = Math.ceil(left / 86_400_000)
  return (
    <span title={exactTime(r.deadline)} className={cn(left < 0 ? 'text-danger-ink' : days <= 2 && 'text-attention-ink')}>
      {left < 0 ? 'Passed' : days <= 1 ? 'Within a day' : `${days} days left`}
    </span>
  )
}

// The queue: every open request and what it waits on.
export function DocumentsPage() {
  const [state, setState] = useState<'open' | 'closed' | 'all'>('open')
  const list = useQuery({
    queryKey: ['document-requests', state],
    queryFn: () => api<DocumentQueue>('GET', `/document-requests?state=${state}`),
    refetchInterval: 5000, // The worker collects vendor results every few seconds.
  })
  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Documents</h1>
        <p className="mt-1 max-w-2xl text-sm text-muted-foreground">
          Documents asked of customers. Files stay with the KYC vendor{list.data && ` (${list.data.vendor})`}; overdue requests go to the risk lead.
        </p>
      </div>
      <div className="flex gap-1" role="tablist" aria-label="Which requests">
        {(['open', 'closed', 'all'] as const).map((s) => (
          <button key={s} role="tab" aria-selected={state === s} onClick={() => setState(s)}
            className={state === s ? 'rounded-md bg-brand-soft px-3 py-1.5 text-sm font-medium text-brand-ink' : 'rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-muted'}>
            {s === 'open' ? 'Open' : s === 'closed' ? 'Closed' : 'All'}
          </button>
        ))}
      </div>
      <Card className="p-0">
        {list.isPending ? <SkeletonRows rows={5} />
          : list.error ? <ErrorState error={list.error} />
            : list.data.items.length === 0 ? <EmptyState title={state === 'open' ? 'No requests open' : 'No requests'}>Request documents from any case with a customer.</EmptyState>
              : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Customer</TableHead><TableHead>Documents</TableHead><TableHead>Reason</TableHead>
                      <TableHead>Where it stands</TableHead><TableHead>Deadline</TableHead><TableHead>Status</TableHead><TableHead>Requested</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {list.data.items.map((r) => (
                      <TableRow key={r.id} className="hover:bg-brand-soft/50">
                        <TableCell><Link to={`/documents/${r.id}`} className="font-medium text-link hover:underline">{r.customer_id}</Link></TableCell>
                        <TableCell>
                          {r.documents.map(kindWord).join(', ')}
                          <span className="block text-xs text-muted-foreground">{r.received} of {r.documents.length} in</span>
                        </TableCell>
                        <TableCell>{reasonWord(r.reason_code)}{r.follow_up_of && <span className="block text-xs text-muted-foreground">Follow-up</span>}</TableCell>
                        <TableCell><WaitingPill r={r} /></TableCell>
                        <TableCell>{r.waiting_on === 'nobody' ? <span className="text-muted-foreground">—</span> : <Deadline r={r} />}</TableCell>
                        <TableCell><StatusPill status={r.status} /></TableCell>
                        <TableCell className="text-muted-foreground">
                          <span title={exactTime(r.requested_at)}>{agoPhrase(r.requested_at)}</span>
                          <span className="block text-xs">{r.requested_by}</span>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
      </Card>
    </div>
  )
}

export function DocumentRequestView() {
  const { id = '' } = useParams()
  const { data, error, isPending } = useQuery({
    queryKey: ['document-request', id],
    queryFn: () => api<DocumentRequestPage>('GET', `/document-requests/${id}`),
    refetchInterval: 5000,
  })
  return (
    <div className="flex flex-col gap-4">
      <Link to="/documents" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Documents
      </Link>
      {isPending ? <Card><SkeletonRows rows={8} /></Card> : error ? <Card><ErrorState error={error} /></Card> : <RequestDetail page={data} />}
    </div>
  )
}

function RequestDetail({ page }: { page: DocumentRequestPage }) {
  const r = page.request
  const user = currentUser()
  const reviewing = page.case.status === 'under_review' && page.case.assignee_id === user.id
  const awaiting = page.case.status === 'requested'
  return (
    <>
      <Card className="gap-0 p-5 shadow-sm">
        <p className="text-sm text-muted-foreground">
          Document request ·{' '}
          <Link to={`/customers/${encodeURIComponent(r.customer_id)}`} className="font-medium text-link hover:underline">{r.customer_id}</Link>
          {r.requested_from && <> · from <Link to={`/cases/${r.requested_from}`} className="font-medium text-link hover:underline">case {r.requested_from.slice(0, 8)}</Link></>}
          {r.follow_up_of && <> · follow-up of <Link to={`/documents/${r.follow_up_of}`} className="font-medium text-link hover:underline">{r.follow_up_of.slice(0, 8)}</Link></>}
        </p>
        <h1 className="mt-1 text-3xl font-semibold tracking-tight">{r.documents.map(kindWord).join(', ')}</h1>
        <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
          <Fact label="Status"><StatusPill status={page.case.status} /></Fact>
          <Fact label="Where it stands"><WaitingPill r={r} /></Fact>
          {r.waiting_on !== 'nobody' && <Fact label="Deadline"><Deadline r={r} /></Fact>}
          <Fact label="Reviewer">{page.case.assignee_id ?? 'Unclaimed'}</Fact>
          {r.propose_unrestrict && <Fact label="On acceptance">Propose lifting the restriction</Fact>}
        </div>
        <p className="mt-4 text-sm"><span className="text-muted-foreground">{reasonWord(r.reason_code)} (internal, never shown to the customer): </span>{r.reason}</p>
      </Card>

      {r.waiting_on === 'vendor' && <VendorBanner r={r} />}
      {page.case.status === 'expired' && (
        <div className="flex gap-2 rounded-xl border border-danger bg-danger-soft p-4 text-sm text-danger-ink" role="status">
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span>
            <span className="font-semibold">Expired without every document.</span> This is never treated as fine; the risk lead has a task.
            {r.overdue_case_id && user.role === 'ops_admin' && <> <Link to={`/document-tasks/${r.overdue_case_id}`} className="font-medium underline">Open the task</Link></>}
          </span>
        </div>
      )}

      <div className="grid grid-cols-3 items-start gap-4">
        <div className="col-span-2 flex flex-col gap-4">
          {page.items.map((item) => (
            <ItemBlock key={item.id} requestId={r.id} item={item} reviewing={reviewing} awaiting={awaiting} />
          ))}
          <Messages messages={page.messages} />
          {page.links.length > 0 && (
            <Block title="Linked cases">
              <ul className="flex flex-col gap-1.5 text-sm">
                {page.links.map((l) => (
                  <li key={l.case_id} className="flex justify-between gap-4">
                    <Link to={`/cases/${l.case_id}`} className="text-link hover:underline">{statusWord(l.case_type)} {l.case_id.slice(0, 8)}</Link>
                    <span className="text-muted-foreground">{statusWord(l.reason)} · {statusWord(l.status)}</span>
                  </li>
                ))}
              </ul>
            </Block>
          )}
          <Block title="Case history">
            <ul className="flex flex-col gap-1.5 text-sm">
              {page.audit.map((e, i) => (
                <li key={i} className="flex justify-between gap-4">
                  <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                  <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                </li>
              ))}
            </ul>
          </Block>
        </div>
        <div className="sticky top-4 flex flex-col gap-4">
          <ReviewPanel page={page} reviewing={reviewing} />
          {page.on_file && (
            <Card className="gap-2 bg-tint p-4 text-sm">
              <h2 className="font-semibold">On file</h2>
              <p className="text-muted-foreground">Compare each document with these.</p>
              <dl className="grid grid-cols-3 gap-x-2 gap-y-1">
                <dt className="text-muted-foreground">Name</dt><dd className="col-span-2 font-medium">{page.on_file.full_name}</dd>
                <dt className="text-muted-foreground">Address</dt><dd className="col-span-2">{addressLine(page.on_file.address)}</dd>
                <dt className="text-muted-foreground">Payout to</dt>
                <dd className="col-span-2">
                  {page.on_file.payout_methods.length === 0 ? 'None'
                    : page.on_file.payout_methods.map((m) => <span key={m.id} className="block">{statusWord(m.kind)} · {m.holder_name}</span>)}
                </dd>
                <dt className="text-muted-foreground">Account</dt><dd className="col-span-2">{statusWord(page.on_file.account_status)}</dd>
              </dl>
            </Card>
          )}
        </div>
      </div>
    </>
  )
}

function addressLine(address: unknown) {
  if (!address || typeof address !== 'object') return <span className="text-muted-foreground">None on file</span>
  return Object.values(address as Record<string, unknown>).filter(Boolean).join(', ')
}

function VendorBanner({ r }: { r: DocumentRequest }) {
  const down = r.vendor.state === 'unreachable'
  return (
    <div className={cn('flex gap-2 rounded-xl border p-4 text-sm', down ? 'border-danger bg-danger-soft text-danger-ink' : 'border-attention bg-attention-soft text-attention-ink')} role="status">
      <CloudOff className="mt-0.5 size-4 shrink-0" aria-hidden />
      <span>
        <span className="font-semibold">{down ? `Waiting on ${r.vendor.name}: it isn't answering.` : `Sending to ${r.vendor.name}.`}</span>{' '}
        {down
          ? <>Down since {r.vendor.down_since ? exactTime(r.vendor.down_since) : 'just now'}, {r.vendor.attempts} {r.vendor.attempts === 1 ? 'try' : 'tries'}; next at {exactTime(r.vendor.next_attempt_at)}. Reminders are paused and nothing expires; the deadline moves by the time it's down.</>
          : 'The deadline starts once the vendor has the request.'}
        {r.vendor.last_error && <span className="mt-1 block text-xs">{r.vendor.last_error}</span>}
      </span>
    </div>
  )
}

// One document: the vendor's result, the checklist the reviewer answers, and the decision.
function ItemBlock({ requestId, item, reviewing, awaiting }: { requestId: string; item: DocumentItem; reviewing: boolean; awaiting: boolean }) {
  const queryClient = useQueryClient()
  const [link, setLink] = useState<DocumentLink | null>(null)
  const [rejecting, setRejecting] = useState(false)
  const [reason, setReason] = useState('')
  const base = `/document-requests/${requestId}/items/${item.id}`
  const view = useMutation({
    mutationFn: () => api<DocumentLink>('GET', `${base}/link`),
    onSuccess: (l) => { setLink(l); window.open(l.url, '_blank', 'noopener') },
  })
  const decide = useMutation({
    mutationFn: (outcome: 'accept' | 'reject') => api('POST', `${base}/decision`, { outcome, reason: outcome === 'reject' ? reason.trim() : null }),
    onSuccess: () => { setRejecting(false); queryClient.invalidateQueries() },
  })
  const allPassed = item.checklist.every((c) => c.latest?.result === 'pass')
  const how = item.received_via === 'manual' ? `Attached by ${item.attached_by}` : item.vendor_result ? VENDOR_RESULT_WORDS[item.vendor_result] : 'Received'
  const statusNote = item.state === 'requested' ? 'Not received yet' : item.received_at ? `${how} · ${exactTime(item.received_at)}` : how
  return (
    <Block title={item.title} note={statusNote} icon={<FileCheck2 className="size-4 text-muted-foreground" aria-hidden />}>
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
          <StatusPill status={item.state} />
          {item.document_ref && <Fact label="Vendor ref"><code className="text-xs">{item.document_ref}</code></Fact>}
          {item.document_ref && isReviewer() && (
            <Button variant="outline" size="sm" className="ml-auto" onClick={() => view.mutate()} disabled={view.isPending}>
              <ExternalLink className="size-3.5" aria-hidden /> View at vendor
            </Button>
          )}
        </div>
        {link && <p className="text-xs text-muted-foreground">Link opened; it expires {exactTime(link.expires_at)} and isn't kept. Each view is recorded.</p>}
        {item.vendor_result === 'wrong_document' && (
          <p className="rounded-md bg-attention-soft p-2 text-sm text-attention-ink">The vendor says this isn't the document asked for.</p>
        )}
        {item.attach_note && <p className="text-sm"><span className="text-muted-foreground">How it arrived: </span>{item.attach_note}</p>}

        {item.state === 'requested' && awaiting && <AttachForm base={base} />}

        {item.state !== 'requested' && (
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b text-left text-xs text-muted-foreground">
                <th className="py-2 pr-3 font-medium">Check</th>
                <th className="px-3 py-2 font-medium">Vendor said</th>
                <th className="px-3 py-2 font-medium">Reviewer</th>
                {reviewing && item.state === 'received' && <th className="py-2 pl-3 text-right font-medium"><span className="sr-only">Answer</span></th>}
              </tr>
            </thead>
            <tbody>
              {item.checklist.map((line) => (
                <CheckRow key={line.check} base={base} line={line} editable={reviewing && item.state === 'received'} />
              ))}
            </tbody>
          </table>
        )}

        {item.reject_reason && <p className="text-sm"><span className="text-muted-foreground">Rejected: </span>{item.reject_reason}</p>}
        {item.decided_by && <p className="text-xs text-muted-foreground">Decided by {item.decided_by}{item.decided_at && ` · ${exactTime(item.decided_at)}`}</p>}

        {reviewing && item.state === 'received' && (
          rejecting ? (
            <div className="flex flex-col gap-2">
              <label className="text-sm font-medium" htmlFor={`reject-${item.id}`}>Why reject it? The customer's follow-up message uses this.</label>
              <Textarea id={`reject-${item.id}`} value={reason} onChange={(e) => setReason(e.target.value)} rows={2} placeholder="e.g. This is a gym card, not a utility bill." />
              <div className="flex gap-2">
                <Button variant="outline" className="border-danger text-danger-ink hover:bg-danger-soft hover:text-danger-ink" disabled={!reason.trim() || decide.isPending} onClick={() => decide.mutate('reject')}>Reject document</Button>
                <Button variant="ghost" onClick={() => setRejecting(false)}>Cancel</Button>
              </div>
            </div>
          ) : (
            <div className="flex items-center gap-2">
              <Button className="bg-success text-primary-foreground hover:bg-success-ink" disabled={!allPassed || decide.isPending} onClick={() => decide.mutate('accept')} aria-describedby={`accept-why-${item.id}`}>Accept</Button>
              <Button variant="outline" onClick={() => setRejecting(true)}>Reject…</Button>
              <span id={`accept-why-${item.id}`} className="text-xs text-muted-foreground">{allPassed ? 'Every check passed.' : 'Accept needs every check passed.'}</span>
            </div>
          )
        )}
        {(view.error ?? decide.error) && <p className="text-sm text-danger-ink" role="alert">{problemText(view.error ?? decide.error)}</p>}
      </div>
    </Block>
  )
}

function Answer({ result }: { result: string | null | undefined }) {
  if (!result) return <span className="text-muted-foreground">—</span>
  return <Pill tone={result === 'pass' ? 'success' : 'danger'}>{result === 'pass' ? 'Pass' : 'Fail'}</Pill>
}

function CheckRow({ base, line, editable }: { base: string; line: DocumentCheckLine; editable: boolean }) {
  const queryClient = useQueryClient()
  const [failing, setFailing] = useState(false)
  const [note, setNote] = useState('')
  const answer = useMutation({
    mutationFn: (result: 'pass' | 'fail') => api('POST', `${base}/checks`, { check: line.check, result, note: result === 'fail' ? note.trim() : null }),
    onSuccess: () => { setFailing(false); setNote(''); queryClient.invalidateQueries() },
  })
  const latest = line.latest
  return (
    <>
      <tr className="border-b last:border-b-0">
        <td className="py-2 pr-3">{line.title}</td>
        <td className="px-3 py-2"><Answer result={line.vendor_said} /></td>
        <td className="px-3 py-2">
          <span className="inline-flex flex-wrap items-center gap-1.5">
            <Answer result={latest?.result} />
            {latest?.disagrees && <Pill tone="attention" outline>Overrules vendor</Pill>}
          </span>
          {latest && <span className="block text-xs text-muted-foreground">{latest.checked_by}{latest.note && ` · ${latest.note}`}</span>}
        </td>
        {editable && (
          <td className="py-2 pl-3 text-right whitespace-nowrap">
            <Button size="sm" variant="outline" disabled={answer.isPending} onClick={() => answer.mutate('pass')} aria-label={`${line.title}: pass`}>Pass</Button>{' '}
            <Button size="sm" variant="outline" disabled={answer.isPending} onClick={() => setFailing(true)} aria-label={`${line.title}: fail`}>Fail…</Button>
          </td>
        )}
      </tr>
      {failing && (
        <tr>
          <td colSpan={4} className="pb-3">
            <div className="flex items-end gap-2">
              <div className="flex flex-1 flex-col gap-1">
                <label className="text-xs font-medium" htmlFor={`fail-${base}-${line.check}`}>What doesn't match?</label>
                <Input id={`fail-${base}-${line.check}`} value={note} onChange={(e) => setNote(e.target.value)} placeholder="e.g. The ID says Jon Smyth" />
              </div>
              <Button size="sm" disabled={!note.trim() || answer.isPending} onClick={() => answer.mutate('fail')}>Record fail</Button>
              <Button size="sm" variant="ghost" onClick={() => setFailing(false)}>Cancel</Button>
            </div>
          </td>
        </tr>
      )}
      {answer.error && <tr><td colSpan={4} className="pb-2 text-sm text-danger-ink" role="alert">{problemText(answer.error)}</td></tr>}
    </>
  )
}

// The customer sent it another way: staff uploaded it to the vendor, and the reference goes here.
function AttachForm({ base }: { base: string }) {
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [ref, setRef] = useState('')
  const [note, setNote] = useState('')
  const attach = useMutation({
    mutationFn: () => api('POST', `${base}/attach`, { document_ref: ref.trim(), note: note.trim() }),
    onSuccess: () => { setOpen(false); queryClient.invalidateQueries() },
  })
  if (!canRequestDocuments()) return null
  if (!open) {
    return (
      <Button variant="outline" size="sm" className="w-fit" onClick={() => setOpen(true)}>
        <Paperclip className="size-3.5" aria-hidden /> Sent another way? Attach it
      </Button>
    )
  }
  return (
    <div className="flex flex-col gap-2 rounded-md border bg-tint p-3">
      <p className="text-sm text-muted-foreground">Upload the document to the vendor first; attach the reference it gives you. The file never comes here.</p>
      <label className="text-sm font-medium" htmlFor={`${base}-ref`}>Vendor reference</label>
      <Input id={`${base}-ref`} value={ref} onChange={(e) => setRef(e.target.value)} placeholder="kyc_doc_…" />
      <label className="text-sm font-medium" htmlFor={`${base}-note`}>How it arrived</label>
      <Input id={`${base}-note`} value={note} onChange={(e) => setNote(e.target.value)} placeholder="e.g. Emailed to support on 26 Nov" />
      <div className="flex gap-2">
        <Button size="sm" disabled={!ref.trim() || !note.trim() || attach.isPending} onClick={() => attach.mutate()}>Attach</Button>
        <Button size="sm" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
      </div>
      {attach.error && <p className="text-sm text-danger-ink" role="alert">{problemText(attach.error)}</p>}
    </div>
  )
}

function Messages({ messages }: { messages: OutboundMessage[] }) {
  return (
    <Block title="Customer messages" note="Sent only when a person presses send" icon={<Mail className="size-4 text-muted-foreground" aria-hidden />}>
      {messages.length === 0 ? <p className="text-sm text-muted-foreground">None.</p> : (
        <div className="flex flex-col gap-3">
          {messages.map((m) => <MessageCard key={m.id} m={m} />)}
        </div>
      )}
    </Block>
  )
}

const MESSAGE_TONES: Record<string, 'success' | 'attention' | 'danger' | 'neutral'> = {
  draft: 'attention', sending: 'attention', sent: 'success', failed: 'danger', discarded: 'neutral',
}

function MessageCard({ m }: { m: OutboundMessage }) {
  const queryClient = useQueryClient()
  const [body, setBody] = useState(m.final_body ?? m.body)
  const [discarding, setDiscarding] = useState(false)
  const [note, setNote] = useState('')
  const done = () => queryClient.invalidateQueries()
  const send = useMutation({
    mutationFn: () => api('POST', `/messages/${m.id}/send`, { body: body.trim() }),
    onSettled: done,
  })
  const discard = useMutation({
    mutationFn: () => api('POST', `/messages/${m.id}/discard`, { note: note.trim() }),
    onSuccess: done,
  })
  const open = ['draft', 'failed', 'sending'].includes(m.state) && canRequestDocuments()
  const edited = body.trim() !== m.body.trim()
  return (
    <div className="rounded-lg border p-3">
      <div className="flex items-center justify-between gap-3">
        <p className="text-sm font-medium">{MESSAGE_WORDS[m.kind]} · {m.subject}</p>
        <Pill tone={MESSAGE_TONES[m.state] ?? 'neutral'}>{statusWord(m.state)}</Pill>
      </div>
      <p className="mt-0.5 text-xs text-muted-foreground">
        Drafted by {m.drafted_by} · {exactTime(m.drafted_at)} · template {m.template_version === 0 ? 'built-in' : `v${m.template_version}`}
        {m.sent_by && m.state === 'sent' && <> · sent by {m.sent_by}{m.sent_at && ` ${exactTime(m.sent_at)}`} · ticket {m.ticket_id}</>}
        {m.discarded_by && <> · discarded by {m.discarded_by}</>}
      </p>
      {open ? (
        <>
          <label className="sr-only" htmlFor={`msg-${m.id}`}>Message text</label>
          <Textarea id={`msg-${m.id}`} className="mt-2 font-mono text-xs" rows={Math.min(12, body.split('\n').length + 1)} value={body} onChange={(e) => setBody(e.target.value)} />
          {m.last_error && <p className="mt-1 text-xs text-danger-ink">Not sent: {m.last_error}</p>}
          {discarding ? (
            <div className="mt-2 flex items-end gap-2">
              <div className="flex flex-1 flex-col gap-1">
                <label className="text-xs font-medium" htmlFor={`discard-${m.id}`}>Why won't it be sent?</label>
                <Input id={`discard-${m.id}`} value={note} onChange={(e) => setNote(e.target.value)} />
              </div>
              <Button size="sm" variant="outline" disabled={!note.trim() || discard.isPending} onClick={() => discard.mutate()}>Discard</Button>
              <Button size="sm" variant="ghost" onClick={() => setDiscarding(false)}>Cancel</Button>
            </div>
          ) : (
            <div className="mt-2 flex items-center gap-2">
              <Button size="sm" disabled={!body.trim() || send.isPending} onClick={() => send.mutate()}>
                <Send className="size-3.5" aria-hidden /> {m.state === 'failed' ? 'Send again' : 'Send to customer'}
              </Button>
              {m.state !== 'sending' && <Button size="sm" variant="ghost" onClick={() => setDiscarding(true)}><Trash2 className="size-3.5" aria-hidden /> Discard</Button>}
              {edited && <span className="text-xs text-muted-foreground">Edited; your text is what's sent and recorded.</span>}
            </div>
          )}
        </>
      ) : (
        <pre className="mt-2 rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap">{m.final_body ?? m.body}</pre>
      )}
      {(send.error ?? discard.error) && <p className="mt-1 text-sm text-danger-ink" role="alert">{problemText(send.error ?? discard.error)}</p>}
    </div>
  )
}

function ReviewPanel({ page, reviewing }: { page: DocumentRequestPage; reviewing: boolean }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [note, setNote] = useState('')
  const [result, setResult] = useState<DocumentResolvedPage['resolved'] | null>(null)
  const id = page.request.id
  const claim = useMutation({ mutationFn: () => api('POST', `/document-requests/${id}/claim`), onSuccess: () => queryClient.invalidateQueries() })
  const resolve = useMutation({
    mutationFn: () => api<DocumentResolvedPage>('POST', `/document-requests/${id}/resolve`, { note: note.trim() }),
    onSuccess: (out) => { setResult(out.resolved); setNote(''); queryClient.invalidateQueries() },
  })
  const undecided = page.items.filter((i) => i.state === 'received' || i.state === 'requested').length
  const rejected = page.items.filter((i) => i.state === 'rejected').length
  const status = page.case.status
  return (
    <Card className="gap-3 p-4">
      <h2 className="text-sm font-semibold">Review</h2>
      {status === 'requested' && <p className="text-sm text-muted-foreground">Waiting for {page.request.documents.length - page.request.received} of {page.request.documents.length} documents.</p>}
      {status === 'received' && (isReviewer()
        ? <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim to review</Button>
        : <p className="text-sm text-muted-foreground">Every document is in; a reviewer claims it.</p>)}
      {status === 'under_review' && !reviewing && <p className="text-sm text-muted-foreground">{page.case.assignee_id} is reviewing this.</p>}
      {reviewing && (
        <>
          <p className="text-sm text-muted-foreground">
            {undecided > 0 ? `Decide every document first (${undecided} left).`
              : rejected > 0 ? `${rejected} rejected: closing drafts a follow-up request for ${rejected === 1 ? 'it' : 'them'}.`
                : page.request.propose_unrestrict ? 'All accepted: closing proposes lifting the restriction, for someone else to approve.' : 'All accepted.'}
          </p>
          <label className="text-sm font-medium" htmlFor="resolve-note">Note</label>
          <Textarea id="resolve-note" value={note} onChange={(e) => setNote(e.target.value)} rows={3} placeholder="What you checked" />
          <Button disabled={undecided > 0 || !note.trim() || resolve.isPending} onClick={() => resolve.mutate()}>Close review</Button>
        </>
      )}
      {result && (
        <div className="flex flex-col gap-1 rounded-md bg-brand-soft p-3 text-sm text-brand-ink" role="status">
          <span className="font-medium">Closed {result.outcome}.</span>
          {result.follow_up_id && <button type="button" className="w-fit text-left underline" onClick={() => navigate(`/documents/${result.follow_up_id}`)}>Open the follow-up request</button>}
          {result.proposal?.action_id && <Link to={`/account-actions/${result.proposal.action_id}`} className="underline">Unrestrict proposed: open it</Link>}
        </div>
      )}
      {(status === 'accepted' || status === 'rejected') && !result && (
        <p className="text-sm text-muted-foreground">Closed {status}.</p>
      )}
      {(claim.error ?? resolve.error) && <p className="text-sm text-danger-ink" role="alert">{problemText(claim.error ?? resolve.error)}</p>}
    </Card>
  )
}

// The risk lead's task for an expired request.
export function DocumentTaskPage() {
  const { id = '' } = useParams()
  const queryClient = useQueryClient()
  const user = currentUser()
  const [note, setNote] = useState('')
  const [outcome, setOutcome] = useState<string>()
  const { data, error, isPending } = useQuery({ queryKey: ['document-task', id], queryFn: () => api<DocumentTask>('GET', `/document-tasks/${id}`) })
  const done = () => { setNote(''); queryClient.invalidateQueries() }
  const claim = useMutation({ mutationFn: () => api('POST', `/document-tasks/${id}/claim`), onSuccess: done })
  const resolve = useMutation({ mutationFn: () => api('POST', `/document-tasks/${id}/resolve`, { outcome, note: note.trim() }), onSuccess: done })
  const words: Record<string, string> = { resolved: 'Handled (say how)', dismissed: 'Dismiss' }
  return (
    <div className="flex flex-col gap-4">
      <Link to="/documents" className="flex w-fit items-center gap-1 text-sm text-muted-foreground hover:text-foreground">
        <ArrowLeft className="size-4" aria-hidden /> Documents
      </Link>
      {isPending ? <Card><SkeletonRows rows={6} /></Card> : error ? <Card><ErrorState error={error} /></Card> : (
        <div className="grid grid-cols-3 items-start gap-4">
          <div className="col-span-2 flex flex-col gap-4">
            <Card className="gap-2 p-5">
              <p className="text-sm text-muted-foreground">Document request expired · {data.case.customer_id}</p>
              <h1 className="text-3xl font-semibold tracking-tight">The customer didn't send everything in time</h1>
              {data.why && <p className="text-sm text-danger-ink">{data.why}</p>}
              <p className="text-sm text-muted-foreground">The request stays expired: it is never closed as fine. Decide what happens next, such as calling the customer, a new request, or keeping the restriction.</p>
              {data.request && <Link to={`/documents/${data.request.request.id}`} className="w-fit text-sm font-medium text-link hover:underline">Open the request</Link>}
            </Card>
            <Block title="Case history">
              <ul className="flex flex-col gap-1.5 text-sm">
                {data.audit.map((e, i) => (
                  <li key={i} className="flex justify-between gap-4">
                    <span>{statusWord(e.action)} <span className="text-muted-foreground">by {e.actor_id}</span></span>
                    <span className="text-muted-foreground">{exactTime(e.occurred_at)}</span>
                  </li>
                ))}
              </ul>
            </Block>
          </div>
          <Card className="sticky top-4 gap-3 p-4">
            <h2 className="text-sm font-semibold">Risk lead</h2>
            <Fact label="Status"><StatusPill status={data.case.status} /></Fact>
            {data.case.status === 'open' && user.role === 'ops_admin' && <Button onClick={() => claim.mutate()} disabled={claim.isPending}>Claim</Button>}
            {data.case.status === 'triaging' && data.case.assignee_id === user.id && (
              <>
                <Choice label="Outcome" value={outcome} onChange={setOutcome} options={data.outcomes.map((o) => ({ value: o, label: words[o] ?? o }))} />
                <label className="text-sm font-medium" htmlFor="task-note">Note</label>
                <Textarea id="task-note" value={note} onChange={(e) => setNote(e.target.value)} rows={3} />
                <Button disabled={!outcome || !note.trim() || resolve.isPending} onClick={() => resolve.mutate()}>Record</Button>
                <p className="text-xs text-muted-foreground">{!outcome ? 'Choose an outcome.' : !note.trim() ? 'Add a note to enable Record.' : 'Ready.'}</p>
              </>
            )}
            {(claim.error ?? resolve.error) && <p className="text-sm text-danger-ink" role="alert">{problemText(claim.error ?? resolve.error)}</p>}
          </Card>
        </div>
      )}
    </div>
  )
}

// Ask for documents from a case.
export function RequestDocuments({ caseId }: { caseId: string }) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [open, setOpen] = useState(false)
  const [kinds, setKinds] = useState<string[]>([])
  const [reasonCode, setReasonCode] = useState<string>()
  const [reason, setReason] = useState('')
  const [days, setDays] = useState('7')
  const [propose, setPropose] = useState(false)
  const request = useMutation({
    mutationFn: () => api<DocumentRequested>('POST', `/cases/${caseId}/document-requests`, {
      documents: kinds, reason_code: reasonCode, reason: reason.trim(), deadline_days: Number(days), propose_unrestrict: propose,
    }),
    onSuccess: (out) => { queryClient.invalidateQueries(); setOpen(false); navigate(`/documents/${out.request_id}`) },
  })
  const dayCount = Number(days)
  const ready = kinds.length > 0 && reasonCode && reason.trim() && dayCount >= 1 && dayCount <= 60
  const toggle = (k: string) => setKinds((ks) => ks.includes(k) ? ks.filter((x) => x !== k) : [...ks, k])
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => setOpen(true)}>Request documents</Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Request documents</DialogTitle>
            <DialogDescription>The request goes to the KYC vendor, and a message to the customer is drafted for you to send.</DialogDescription>
          </DialogHeader>
          <fieldset className="flex flex-col gap-1.5">
            <legend className="mb-1 text-sm font-medium">Documents</legend>
            {KIND_OPTIONS.map((k) => (
              <label key={k.value} className="flex items-center gap-2 text-sm">
                <input type="checkbox" className="size-4 accent-brand" checked={kinds.includes(k.value)} onChange={() => toggle(k.value)} />
                {k.label}
              </label>
            ))}
          </fieldset>
          <div className="flex flex-col gap-1.5">
            <span className="text-sm font-medium">Reason</span>
            <Choice label="Reason" value={reasonCode} onChange={setReasonCode} options={REASON_OPTIONS} />
          </div>
          <div className="flex flex-col gap-1.5">
            <label className="text-sm font-medium" htmlFor="doc-reason">Internal note</label>
            <Textarea id="doc-reason" value={reason} onChange={(e) => setReason(e.target.value)} rows={2} placeholder="Why we need them. Never shown to the customer." />
          </div>
          <div className="flex flex-col gap-1.5">
            <label className="text-sm font-medium" htmlFor="doc-days">Days to respond</label>
            <Input id="doc-days" type="number" min={1} max={60} value={days} onChange={(e) => setDays(e.target.value)} className="w-24" />
            <span className="text-xs text-muted-foreground">Counted from when the vendor has the request.</span>
          </div>
          <label className="flex items-start gap-2 text-sm">
            <input type="checkbox" className="mt-0.5 size-4 accent-brand" checked={propose} onChange={(e) => setPropose(e.target.checked)} />
            <span>If every document is accepted, propose lifting the restriction <span className="block text-xs text-muted-foreground">Someone other than the reviewer approves it.</span></span>
          </label>
          {request.error && <p className="text-sm text-danger-ink" role="alert">{problemText(request.error)}</p>}
          <DialogFooter>
            <Button variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
            <Button disabled={!ready || request.isPending} onClick={() => request.mutate()}>Request</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
