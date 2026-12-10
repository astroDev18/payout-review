import { ShieldCheck } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { ApiError, startSession } from '@/api/client'
import type { components } from '@/api/schema'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'

type Outcome = components['schemas']['SignInOutcome']

// Sign-in for a pilot: a password and an authenticator code. A first sign-in shows the secret to
// add to an authenticator app, then asks for its code. The session lasts this tab, up to 8 hours.
export function SignInPage() {
  const [userId, setUserId] = useState('')
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [enrol, setEnrol] = useState<components['schemas']['Enrolment'] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    try {
      const response = await fetch('/auth/sign-in', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ user_id: userId, password, code }),
      })
      const body = await response.json()
      if (!response.ok) throw new ApiError(response.status, response.headers.get('X-Trace-Id'), body?.errors ?? [], body)
      const outcome = body as Outcome
      if (outcome.enroll) {
        setEnrol(outcome.enroll)
        setCode('')
      } else if (outcome.session) {
        startSession(outcome.session)
        window.location.assign('/app/')
      }
    } catch (e) {
      setError(e instanceof ApiError ? e.message : 'Sign-in is unavailable. Try again in a minute.')
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="flex min-h-svh items-center justify-center bg-muted/40 p-6">
      <Card className="w-full max-w-sm gap-5 p-6 shadow-sm">
        <div className="flex items-center gap-2">
          <ShieldCheck className="size-5 text-brand-ink" aria-hidden />
          <h1 className="text-lg font-semibold">Payout Review</h1>
        </div>
        <form className="flex flex-col gap-4" onSubmit={submit}>
          <label className="flex flex-col gap-1.5 text-sm font-medium">
            User ID
            <Input autoComplete="username" value={userId} onChange={(e) => setUserId(e.target.value)} required autoFocus />
          </label>
          <label className="flex flex-col gap-1.5 text-sm font-medium">
            Password
            <Input type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
          </label>
          {enrol && (
            <div className="flex flex-col gap-2 rounded-lg border bg-brand-soft/40 p-3 text-sm">
              <p className="font-medium">Set up your authenticator app</p>
              <p className="text-muted-foreground">Add an account in your authenticator app with this key, then enter the 6-digit code it shows.</p>
              <code className="break-all rounded bg-card px-2 py-1 text-xs select-all">{enrol.secret}</code>
              <a className="text-xs text-brand-ink underline" href={enrol.otpauth_uri}>Open in an authenticator app on this device</a>
            </div>
          )}
          <label className="flex flex-col gap-1.5 text-sm font-medium">
            Authenticator code
            <Input inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" maxLength={6} placeholder={enrol ? 'From the app you just set up' : 'Leave empty on your first sign-in'}
              value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))} required={enrol !== null} />
          </label>
          {error && <p role="alert" className="text-sm text-danger-ink">{error}</p>}
          <Button type="submit" disabled={busy}>{busy ? 'Signing in…' : enrol ? 'Confirm and sign in' : 'Sign in'}</Button>
        </form>
        <p className="text-xs text-muted-foreground">Accounts are created by your team's admin. Five wrong tries lock the account for 15 minutes.</p>
      </Card>
    </main>
  )
}
