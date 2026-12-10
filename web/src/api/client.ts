// The one way the app talks to the API. In the demo a token comes from /demo/token for the user
// chosen in the switcher; anywhere else people sign in with a password and an authenticator code,
// and the session's token is kept for this tab only.
import type { components } from './schema'

export type CaseSummary = components['schemas']['CaseSummary']
export type CaseDetail = components['schemas']['CaseDetail']
export type Investigation = components['schemas']['Investigation']
export type CheckResult = components['schemas']['CheckResult']
export type Reason = components['schemas']['Reason']
export type AuditTrail = components['schemas']['AuditTrail']
export type Problem = components['schemas']['Problem']
export type ReasonProcedure = components['schemas']['ReasonProcedure']
export type Procedure = components['schemas']['Procedure']
export type SimilarCase = components['schemas']['SimilarCase']
export type PolicyHistory = components['schemas']['PolicyHistory']
export type PolicyVersion = components['schemas']['PolicyVersion']
export type ThresholdField = components['schemas']['ThresholdField']
export type PolicyComparison = components['schemas']['PolicyComparison']
export type ProcedureCoverage = components['schemas']['ProcedureCoverage']
export type CoverageRow = components['schemas']['CoverageRow']
export type SOPSuggestions = components['schemas']['SOPSuggestions']
export type SOPSuggestion = components['schemas']['SOPSuggestion']
export type ProcessorCaseDetail = components['schemas']['ProcessorCaseDetail']
export type ProcessorAdapter = components['schemas']['ProcessorAdapter']
export type ProcessorReportSummary = components['schemas']['ProcessorReportSummary']
export type StatusMapVersion = components['schemas']['StatusMapVersion']
export type StatusDraft = components['schemas']['StatusDraft']

export const DEMO_USERS = [
  { id: 'reviewer-1', label: 'Reviewer 1', role: 'reviewer' },
  { id: 'reviewer-2', label: 'Reviewer 2', role: 'reviewer' },
  { id: 'ops-admin', label: 'Ops admin', role: 'ops_admin' },
  { id: 'compliance-analyst', label: 'Compliance', role: 'finance_compliance' },
  { id: 'support-agent', label: 'Support', role: 'support' },
] as const
export type AppUser = { id: string; label: string; role: string }

const USER_KEY = 'payout-review.user'
const SESSION_KEY = 'payout-review.session'

type StoredSession = { token: string; expires_at: string; user_id: string; role: string }

// How people sign in here, read once before the app renders.
let authMode: 'demo' | 'password_mfa' = 'password_mfa'
export async function loadAuthMode(): Promise<'demo' | 'password_mfa'> {
  const response = await fetch('/auth/config')
  if (response.ok) authMode = ((await response.json()) as { mode: typeof authMode }).mode
  return authMode
}
export const isDemo = () => authMode === 'demo'

function storedSession(): StoredSession | null {
  const raw = sessionStorage.getItem(SESSION_KEY)
  if (!raw) return null
  const session = JSON.parse(raw) as StoredSession
  return Date.parse(session.expires_at) > Date.now() ? session : null
}

export const signedIn = () => isDemo() || storedSession() !== null

export function startSession(session: StoredSession) {
  sessionStorage.setItem(SESSION_KEY, JSON.stringify(session))
}

export async function signOut() {
  if (!isDemo()) {
    await api('POST', '/auth/sign-out').catch(() => undefined) // Ended server-side; cleared here regardless.
    sessionStorage.removeItem(SESSION_KEY)
  }
  window.location.assign('/app/')
}

export function currentUser(): AppUser {
  if (!isDemo()) {
    const session = storedSession()
    return session ? { id: session.user_id, label: session.user_id, role: session.role } : { id: '', label: '', role: '' }
  }
  const saved = localStorage.getItem(USER_KEY)
  return DEMO_USERS.find((u) => u.id === saved) ?? DEMO_USERS[0]
}

export function switchUser(id: string) {
  localStorage.setItem(USER_KEY, id)
  tokens.clear()
}

// An API refusal, with every problem and the trace ID support needs.
export class ApiError extends Error {
  readonly status: number
  readonly traceId: string | null
  readonly problems: Problem[]
  readonly body: unknown // The response as sent, for answers that come with a 4xx.
  constructor(status: number, traceId: string | null, problems: Problem[], body: unknown = null) {
    super(problems.map((p) => p.message).join(' ') || `Request failed (${status})`)
    this.status = status
    this.traceId = traceId
    this.problems = problems
    this.body = body
  }
}

// One demo token request per user at a time: the page's first queries share it.
const tokens = new Map<string, { token: Promise<string>; expires: number }>()

async function tokenFor(userId: string): Promise<string> {
  if (!isDemo()) {
    const session = storedSession()
    if (!session) throw notSignedIn()
    return session.token
  }
  const cached = tokens.get(userId)
  if (cached && cached.expires > Date.now()) return cached.token
  const token = fetch(`/demo/token?user=${encodeURIComponent(userId)}`).then(async (response) => {
    if (!response.ok) throw new ApiError(response.status, null, [{ field: 'user', code: 'no_token', message: 'Could not sign in as this user.' }])
    return ((await response.json()) as { token: string }).token
  })
  tokens.set(userId, { token, expires: Date.now() + 50 * 60 * 1000 }) // Tokens last an hour.
  token.catch(() => tokens.delete(userId))
  return token
}

function notSignedIn() {
  return new ApiError(401, null, [{ field: 'session', code: 'signed_out', message: 'Your session ended. Sign in again.' }])
}

// A refused session (expired, signed out elsewhere, role changed) goes back to sign-in.
function endSessionOn401(status: number) {
  if (status === 401 && !isDemo() && storedSession()) {
    sessionStorage.removeItem(SESSION_KEY)
    window.location.assign('/app/')
  }
}

// For calls whose refusal is an answer, not a failure (a proposal refused because an opposite
// action is open answers 409 with the action it conflicts with): returns that body too.
export async function apiAnswer<T>(path: string, body: unknown, answers: number[]): Promise<T> {
  try {
    return await api<T>('POST', path, body)
  } catch (error) {
    if (error instanceof ApiError && answers.includes(error.status) && error.body) return error.body as T
    throw error
  }
}

export async function api<T>(method: 'GET' | 'POST', path: string, body?: unknown): Promise<T> {
  return (await apiPage<T>(method, path, body)).data
}

// api with the response headers too, for lists that page by cursor (X-Next-Cursor).
export async function apiPage<T>(method: 'GET' | 'POST', path: string, body?: unknown): Promise<{ data: T; next: string | null }> {
  const token = await tokenFor(currentUser().id)
  const response = await fetch(path, {
    method,
    headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const text = await response.text()
  const parsed = text ? JSON.parse(text) : null
  if (!response.ok) {
    endSessionOn401(response.status)
    throw new ApiError(response.status, response.headers.get('X-Trace-Id') ?? parsed?.trace_id ?? null, parsed?.errors ?? [], parsed)
  }
  return { data: parsed as T, next: response.headers.get('X-Next-Cursor') }
}

export type BacktestReport = components['schemas']['BacktestReport']
export type BacktestColumns = components['schemas']['BacktestColumns']
export type BacktestDisagreement = components['schemas']['BacktestDisagreement']
export type BacktestOptions = components['schemas']['BacktestOptions']
export type ReconcileReport = components['schemas']['ReconcileReport']
export type ReconcileOptions = components['schemas']['ReconcileOptions']

// A multipart upload: files and a JSON options part. The file stays in the browser's memory and
// is sent again for each run, since the server keeps nothing.
export async function upload(path: string, parts: Record<string, Blob | object>): Promise<Response> {
  const token = await tokenFor(currentUser().id)
  const form = new FormData()
  for (const [name, value] of Object.entries(parts)) {
    form.append(name, value instanceof Blob ? value : new Blob([JSON.stringify(value)], { type: 'application/json' }), name)
  }
  const response = await fetch(path, { method: 'POST', headers: { Authorization: `Bearer ${token}` }, body: form })
  if (!response.ok) {
    const parsed = await response.json().catch(() => null)
    throw new ApiError(response.status, response.headers.get('X-Trace-Id') ?? parsed?.trace_id ?? null, parsed?.errors ?? [], parsed)
  }
  return response
}

export async function uploadJSON<T>(path: string, parts: Record<string, Blob | object>): Promise<T> {
  return (await upload(path, parts)).json() as Promise<T>
}

// The sample files that ship with the product.
export async function sampleFile(name: string): Promise<File> {
  const token = await tokenFor(currentUser().id)
  const response = await fetch(`/ops/backtests/samples/${name}`, { headers: { Authorization: `Bearer ${token}` } })
  if (!response.ok) throw new ApiError(response.status, response.headers.get('X-Trace-Id'), [])
  return new File([await response.blob()], `sample-${name}`, { type: 'text/csv' })
}
