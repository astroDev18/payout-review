import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api, ApiError, currentUser } from '@/api/client'
import type { components } from '@/api/schema'
import { EmptyState, ErrorState, SkeletonRows } from '@/components/states'
import { Pill } from '@/components/status'
import { exactTime } from '@/lib/format'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from '@/components/ui/select'
import {
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow,
} from '@/components/ui/table'

type StaffAccount = components['schemas']['StaffAccount']

const ROLES = [
  { value: 'reviewer', label: 'Reviewer' },
  { value: 'ops_admin', label: 'Ops admin' },
  { value: 'finance_compliance', label: 'Compliance' },
  { value: 'support', label: 'Support' },
]
const roleLabel = (r: string) => ROLES.find((x) => x.value === r)?.label ?? r

// The operator's admin manages who can sign in: add someone with a temporary password (they enrol
// an authenticator at first sign-in), change a role, reset, or disable. Every change is recorded.
export function AccountsPage() {
  const user = currentUser()
  const client = useQueryClient()
  const { data, error, isPending } = useQuery({ queryKey: ['accounts'], queryFn: () => api<{ accounts: StaffAccount[] }>('GET', '/admin/accounts') })
  const refresh = () => client.invalidateQueries({ queryKey: ['accounts'] })
  const act = useMutation({
    mutationFn: ({ path, body }: { path: string; body: unknown }) => api('POST', path, body),
    onSuccess: refresh,
  })

  function ask(label: string): string | null {
    const value = window.prompt(label)
    return value && value.trim() ? value.trim() : null
  }

  return (
    <div className="flex flex-col gap-6">
      <div>
        <h1 className="text-3xl font-semibold tracking-tight">Accounts</h1>
        <p className="text-sm text-muted-foreground">Who can sign in, and as what. Changes end that person's sessions at once.</p>
      </div>
      <AddAccount onAdded={refresh} />
      <Card className="gap-0 py-0 shadow-sm">
        {error ? <ErrorState error={error} /> : isPending ? <SkeletonRows rows={4} /> : !data?.accounts.length ? <EmptyState title="No staff accounts yet" /> : (
          <Table>
            <TableHeader>
              <TableRow><TableHead>User</TableHead><TableHead>Role</TableHead><TableHead>Sign-in</TableHead><TableHead className="text-right">Change</TableHead></TableRow>
            </TableHeader>
            <TableBody>
              {data.accounts.map((a) => (
                <TableRow key={a.user_id}>
                  <TableCell className="font-medium">{a.user_id}{a.user_id === user.id && <span className="text-muted-foreground"> (you)</span>}</TableCell>
                  <TableCell>{roleLabel(a.role)}</TableCell>
                  <TableCell>
                    {a.disabled ? <Pill tone="neutral">Disabled</Pill>
                      : !a.has_sign_in ? <Pill tone="neutral">No password (demo or service user)</Pill>
                        : a.locked_until ? <Pill tone="attention">Locked after failed tries</Pill>
                          : a.mfa_enrolled ? <Pill tone="success">Password and authenticator</Pill>
                            : <Pill tone="attention">Not signed in yet</Pill>}
                  </TableCell>
                  <TableCell className="text-right">
                    {a.user_id !== user.id && !a.disabled && (
                      <div className="flex justify-end gap-2">
                        <Select onValueChange={(role) => {
                          const note = ask(`Why is ${a.user_id} becoming ${roleLabel(String(role))}?`)
                          if (note) act.mutate({ path: `/admin/accounts/${a.user_id}/role`, body: { role, note } })
                        }}>
                          <SelectTrigger size="sm" aria-label={`Change ${a.user_id}'s role`}><SelectValue placeholder="Change role" /></SelectTrigger>
                          <SelectContent>{ROLES.filter((r) => r.value !== a.role).map((r) => <SelectItem key={r.value} value={r.value}>{r.label}</SelectItem>)}</SelectContent>
                        </Select>
                        {a.has_sign_in && <Button variant="outline" size="sm" onClick={() => {
                          const password = ask(`A new temporary password for ${a.user_id} (12+ characters). Their authenticator is cleared too.`)
                          if (password) act.mutate({ path: `/admin/accounts/${a.user_id}/reset`, body: { password } })
                        }}>Reset</Button>}
                        {a.has_sign_in && <Button variant="outline" size="sm" onClick={() => {
                          const note = ask(`Why is ${a.user_id} being disabled?`)
                          if (note) act.mutate({ path: `/admin/accounts/${a.user_id}/disable`, body: { note } })
                        }}>Disable</Button>}
                      </div>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Card>
      {act.error && <p role="alert" className="text-sm text-danger-ink">{act.error instanceof ApiError ? act.error.message : 'That change failed.'}</p>}
      <APIKeys />
    </div>
  )
}

type APIKey = components['schemas']['APIKey']
type IssuedAPIKey = components['schemas']['IssuedAPIKey']

// Keys for the operator's own systems (the wallet, the data feed): they call the API with one
// instead of signing in. A key is shown once; rotate by issuing the new one, then revoking the old.
function APIKeys() {
  const client = useQueryClient()
  const { data, error, isPending } = useQuery({ queryKey: ['api-keys'], queryFn: () => api<{ keys: APIKey[] }>('GET', '/admin/api-keys') })
  const refresh = () => client.invalidateQueries({ queryKey: ['api-keys'] })
  const [system, setSystem] = useState('')
  const [label, setLabel] = useState('')
  const [issued, setIssued] = useState<IssuedAPIKey | null>(null)
  const [copied, setCopied] = useState(false)
  const shown = useRef<HTMLDivElement>(null)
  // The key is shown once: bring it into view so it can't be missed below the fold.
  useEffect(() => { if (issued) shown.current?.scrollIntoView({ block: 'center' }) }, [issued])
  const issue = useMutation({
    mutationFn: () => api<IssuedAPIKey>('POST', '/admin/api-keys', { user_id: system, label }),
    onSuccess: (key) => { setIssued(key); setCopied(false); setSystem(''); setLabel(''); refresh() },
  })
  const revoke = useMutation({
    mutationFn: (id: string) => api('POST', `/admin/api-keys/${id}/revoke`, {}),
    onSuccess: refresh,
  })
  function submit(event: FormEvent) {
    event.preventDefault()
    issue.mutate()
  }

  return (
    <section className="flex flex-col gap-3" aria-labelledby="api-keys-heading">
      <div>
        <h2 id="api-keys-heading" className="text-base font-semibold">API keys for your systems</h2>
        <p className="text-sm text-muted-foreground">Your wallet and data feed call the API with a key instead of signing in. A key can only send data and withdrawals, never review them.</p>
      </div>
      <Card className="gap-3 p-4">
        <form className="flex flex-wrap items-end gap-3" onSubmit={submit}>
          <label className="flex flex-col gap-1 text-xs font-medium">System
            <Input value={system} onChange={(e) => setSystem(e.target.value)} placeholder="wallet-prod" pattern="[a-z0-9][a-z0-9\-]{1,62}" title="Lowercase letters, digits and dashes" required />
          </label>
          <label className="flex flex-col gap-1 text-xs font-medium">What uses it
            <Input className="w-64" value={label} onChange={(e) => setLabel(e.target.value)} placeholder="Production wallet" maxLength={200} required />
          </label>
          <Button type="submit" disabled={issue.isPending}>Issue key</Button>
        </form>
        {issue.error && <p role="alert" className="text-sm text-danger-ink">{issue.error instanceof ApiError ? issue.error.message : 'Could not issue the key.'}</p>}
        {issued && (
          <div ref={shown} className="flex flex-col gap-2 rounded-lg border border-attention bg-attention-soft p-3" role="status">
            <p className="text-sm font-medium text-attention-ink">Copy this key now. It won't be shown again.</p>
            <div className="flex flex-wrap items-center gap-2">
              <code className="rounded bg-card px-2 py-1 font-mono text-xs break-all" aria-label="The new key">{issued.key}</code>
              <Button size="sm" variant="outline" onClick={() => { void navigator.clipboard?.writeText(issued.key); setCopied(true) }}>{copied ? 'Copied' : 'Copy'}</Button>
              <Button size="sm" variant="ghost" onClick={() => setIssued(null)}>Done</Button>
            </div>
            <p className="text-xs text-muted-foreground">Put it in {issued.user_id}'s secret store and send it as <code className="font-mono">Authorization: Bearer …</code>. Never in email or chat.</p>
          </div>
        )}
      </Card>
      <Card className="gap-0 py-0 shadow-sm">
        {error ? <ErrorState error={error} /> : isPending ? <SkeletonRows rows={2} /> : !data?.keys.length ? <EmptyState title="No keys yet" /> : (
          <Table>
            <TableHeader>
              <TableRow><TableHead>Key</TableHead><TableHead>System</TableHead><TableHead>Issued</TableHead><TableHead>State</TableHead><TableHead className="text-right"><span className="sr-only">Revoke</span></TableHead></TableRow>
            </TableHeader>
            <TableBody>
              {data.keys.map((k) => (
                <TableRow key={k.id}>
                  <TableCell><code className="font-mono text-xs">{k.prefix}…</code><div className="text-xs text-muted-foreground">{k.label}</div></TableCell>
                  <TableCell>{k.user_id}</TableCell>
                  <TableCell className="text-sm">{exactTime(k.created_at)}<div className="text-xs text-muted-foreground">by {k.created_by}</div></TableCell>
                  <TableCell>{k.revoked_at ? <Pill tone="neutral">Revoked {exactTime(k.revoked_at)}</Pill> : <Pill tone="success">Live</Pill>}</TableCell>
                  <TableCell className="text-right">
                    {!k.revoked_at && <Button variant="outline" size="sm" aria-label={`Revoke ${k.prefix}`} disabled={revoke.isPending} onClick={() => {
                      if (window.confirm(`Revoke ${k.prefix}…? ${k.user_id} is refused with it at once.`)) revoke.mutate(k.id)
                    }}>Revoke</Button>}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Card>
      {revoke.error && <p role="alert" className="text-sm text-danger-ink">{revoke.error instanceof ApiError ? revoke.error.message : 'Could not revoke the key.'}</p>}
    </section>
  )
}

function AddAccount({ onAdded }: { onAdded: () => void }) {
  const [userId, setUserId] = useState('')
  const [role, setRole] = useState('reviewer')
  const [password, setPassword] = useState('')
  const add = useMutation({
    mutationFn: () => api('POST', '/admin/accounts', { user_id: userId, role, password }),
    onSuccess: () => { setUserId(''); setPassword(''); onAdded() },
  })
  function submit(event: FormEvent) {
    event.preventDefault()
    add.mutate()
  }
  return (
    <Card className="gap-3 p-4">
      <h2 className="text-sm font-semibold">Add someone</h2>
      <form className="flex flex-wrap items-end gap-3" onSubmit={submit}>
        <label className="flex flex-col gap-1 text-xs font-medium">User ID<Input value={userId} onChange={(e) => setUserId(e.target.value)} placeholder="jane.doe" required /></label>
        <label className="flex flex-col gap-1 text-xs font-medium">Role
          <Select value={role} onValueChange={(v) => setRole(String(v))}>
            <SelectTrigger className="w-40"><SelectValue /></SelectTrigger>
            <SelectContent>{ROLES.map((r) => <SelectItem key={r.value} value={r.value}>{r.label}</SelectItem>)}</SelectContent>
          </Select>
        </label>
        <label className="flex flex-col gap-1 text-xs font-medium">Temporary password<Input type="password" autoComplete="new-password" minLength={12} value={password} onChange={(e) => setPassword(e.target.value)} required /></label>
        <Button type="submit" disabled={add.isPending}>Add</Button>
      </form>
      <p className="text-xs text-muted-foreground">Give them the password in person or by phone, never in the same message as the user ID. They set up an authenticator app at first sign-in.</p>
      {add.error && <p role="alert" className="text-sm text-danger-ink">{add.error instanceof ApiError ? add.error.message : 'Could not add the account.'}</p>}
    </Card>
  )
}
