import AxeBuilder from '@axe-core/playwright'
import { expect, test, type APIRequestContext, type Page } from '@playwright/test'

// Each screen is shot to screenshots/<width>/<screen>.png for review, and checked by axe:
// any serious or critical accessibility issue fails the run.

async function token(request: APIRequestContext, user: string): Promise<string> {
  const response = await request.get(`/demo/token?user=${user}`)
  return (await response.json()).token
}

type Row = { id: string; case_type: string; status: string; recommendation: string | null; blocks_approval: boolean; assignee_id: string | null }

// A held withdrawal for reviewer-1 to decide: claims one from the queue if they have none.
async function caseToReview(request: APIRequestContext): Promise<string> {
  const auth = { Authorization: `Bearer ${await token(request, 'reviewer-1')}` }
  const rows: Row[] = await (await request.get('/cases?view=open&limit=100', { headers: auth })).json()
  const mine = rows.find((r) => r.assignee_id === 'reviewer-1' && r.status === 'claimed' && r.recommendation === 'hold')
  if (mine) return mine.id
  const queued = rows.find((r) => r.status === 'queued' && r.recommendation === 'hold')
  if (!queued) throw new Error('no held withdrawal in the queue: press Load new data in the demo console')
  await request.post(`/cases/${queued.id}/claim`, { headers: auth })
  return queued.id
}

async function viewAs(page: Page, user: string) {
  await page.addInitScript((id) => {
    localStorage.setItem('payout-review.user', id)
    // The tutorial opens on a first visit; these shots are of the screens themselves.
    localStorage.setItem('payout-review.tour', JSON.stringify({ open: false, step: 0, seen: true }))
  }, user)
}

async function shoot(page: Page, name: string, width: string, fullPage = false) {
  await page.waitForLoadState('networkidle')
  await expect(page.locator('[aria-busy="true"]')).toHaveCount(0)
  // The viewport: what a person sees on arrival, which is what the review judges. Long reports
  // are also shot whole.
  await page.screenshot({ path: `screenshots/${width}/${name}.png`, animations: 'disabled', fullPage })
  const results = await new AxeBuilder({ page }).analyze()
  const serious = results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
  expect(serious.map((v) => `${v.id}: ${v.help} (${v.nodes.length})`)).toEqual([])
}

test('queue, as a reviewer', async ({ page }, info) => {
  await viewAs(page, 'reviewer-1')
  await caseToReview(page.request)
  await page.goto('/app/')
  await shoot(page, 'queue', info.project.name)
})

test('all cases, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/all')
  await shoot(page, 'all-cases', info.project.name)
})

// Ops writes a procedure for the case's first reason, if none exists, so one shows inline.
async function procedureForFirstReason(request: APIRequestContext, caseId: string) {
  const reviewer = { Authorization: `Bearer ${await token(request, 'reviewer-1')}` }
  const ops = { Authorization: `Bearer ${await token(request, 'ops-admin')}` }
  const detail = await (await request.get(`/cases/${caseId}`, { headers: reviewer })).json()
  const first = detail.withdrawal?.procedures?.[0]
  if (!first || first.procedure) return
  await request.post('/procedures', {
    headers: ops,
    data: {
      case_type: 'withdrawal', reason_code: first.reason_code, based_on_version: 0,
      verify: 'What the reason says, against the customer\'s record in the admin tool.',
      where_to_look: 'Admin > Customer, and the processor portal for any deposit it names.',
      what_to_do: 'If the cause is fixed upstream, re-run the checks; otherwise hold and say what is missing.',
      escalate_when: 'The customer was held for this reason before, or the amount is over $5,000.',
      note: 'Written for the demo',
    },
  })
}

test('case detail, deciding', async ({ page }, info) => {
  await viewAs(page, 'reviewer-1')
  const id = await caseToReview(page.request)
  await procedureForFirstReason(page.request, id)
  await page.goto(`/app/cases/${id}`)
  await shoot(page, 'case-detail', info.project.name)
})

test('audit trail, as compliance', async ({ page }, info) => {
  const id = await caseToReview(page.request)
  await viewAs(page, 'compliance-analyst')
  await page.goto(`/app/cases/${id}/audit`)
  await shoot(page, 'audit', info.project.name)
})

test('customer, as a reviewer', async ({ page }, info) => {
  const id = await caseToReview(page.request)
  const auth = { Authorization: `Bearer ${await token(page.request, 'reviewer-1')}` }
  const detail = await (await page.request.get(`/cases/${id}`, { headers: auth })).json()
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/customers/${detail.case.customer_id}`)
  await shoot(page, 'customer', info.project.name)
})

test('rules, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/rules')
  await shoot(page, 'rules', info.project.name)
})

test('rules: a proposed change and its preview', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/rules')
  await page.getByRole('button', { name: 'Change thresholds' }).click()
  const limit = page.getByLabel('Large-withdrawal limit')
  await limit.fill('100')
  await page.getByRole('button', { name: 'Preview the effect' }).click()
  await expect(page.getByText(/re-run on today's data/)).toBeVisible()
  await shoot(page, 'rules-publish', info.project.name)
})

test('procedures, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/procedures')
  await shoot(page, 'procedures', info.project.name)
})

test('procedures: SOP import suggestions', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/procedures')
  await page.getByRole('button', { name: 'Import from an SOP' }).click()
  await page.getByLabel('SOP text').fill('# Chargebacks\nA deposit charged back means the payout waits for the dispute.\n\n# Velocity\nMany withdrawals in a short time need a call to the customer.\n\n# Office hours\nThe team works 9 to 5.')
  await page.getByRole('button', { name: 'Suggest mappings' }).click()
  await expect(page.getByText(/matched a reason/)).toBeVisible()
  await shoot(page, 'procedures-sop', info.project.name)
})

test('backtest, before a file', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/backtest')
  await shoot(page, 'backtest', info.project.name)
})

test('backtest: the sample mapped, then its report', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/backtest')
  await page.getByRole('button', { name: 'Try the sample file' }).click()
  await expect(page.getByText('2. Map the columns')).toBeVisible()
  await shoot(page, 'backtest-mapping', info.project.name)
  await page.getByRole('button', { name: 'Run backtest' }).click()
  await expect(page.getByRole('heading', { name: 'Report', exact: true })).toBeVisible()
  await page.getByRole('heading', { name: 'Report', exact: true }).scrollIntoViewIfNeeded()
  await shoot(page, 'backtest-report', info.project.name)
  await shoot(page, 'backtest-report-full', info.project.name, true)
})

test('backtest: declines against the tracker', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/backtest')
  await page.getByRole('tab', { name: 'Declines and chargebacks' }).click()
  await page.getByRole('button', { name: 'Try the sample files' }).click()
  await expect(page.getByText('2. Map the columns')).toBeVisible()
  await page.getByRole('button', { name: 'Run backtest' }).click()
  await expect(page.getByRole('heading', { name: 'Report', exact: true })).toBeVisible()
  await shoot(page, 'backtest-reconciliation-full', info.project.name, true)
})

test('no permission, as support', async ({ page }, info) => {
  await viewAs(page, 'support-agent')
  await page.goto('/app/')
  await shoot(page, 'no-permission', info.project.name)
})

// Behaviour, not looks: a reviewer claims a clean case and approves it with the keyboard alone.
test('claim and approve a clean case by keyboard', async ({ page }) => {
  test.skip(test.info().project.name !== 'desktop-1440', 'one run is enough: it changes data')
  const auth = { Authorization: `Bearer ${await token(page.request, 'reviewer-1')}` }
  const rows: Row[] = await (await page.request.get('/cases?limit=100', { headers: auth })).json()
  const clean = rows.find((r) => r.status === 'queued' && r.recommendation === 'approve')
  test.skip(!clean, 'no clean case waiting: press Load new data in the demo console')
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/cases/${clean!.id}`)
  await expect(page.getByRole('button', { name: /^Claim case/ })).toBeVisible()
  await page.keyboard.press('c')
  await expect(page.getByRole('button', { name: /^Approve/ })).toBeEnabled()
  await page.keyboard.press('a')
  await expect(page.getByText('Final: a decision can\'t be edited.')).toBeVisible()
  const after = await (await page.request.get(`/cases/${clean!.id}`, { headers: auth })).json()
  expect(after.case.status).toBe('approved')
})

// An open processor case of a type, as ops sees the queue; claimed for reviewer-1 when asked.
async function processorCase(request: APIRequestContext, caseType: string, claimFor?: string): Promise<string> {
  const ops = { Authorization: `Bearer ${await token(request, 'ops-admin')}` }
  const rows: Row[] = await (await request.get(`/cases?limit=100&case_type=${caseType}`, { headers: ops })).json()
  const open = rows.find((r) => (claimFor ? r.assignee_id === claimFor || r.assignee_id === null : true) && ['declined', 'open', 'under_review'].includes(r.status))
  if (!open) throw new Error(`no open ${caseType} case: run a batch (docker compose run --rm batch)`)
  if (claimFor && open.assignee_id === null) {
    await request.post(`/cases/${open.id}/claim`, { headers: { Authorization: `Bearer ${await token(request, claimFor)}` } })
  }
  return open.id
}

test('processor case: a chargeback to resolve', async ({ page }, info) => {
  await viewAs(page, 'reviewer-1')
  const id = await processorCase(page.request, 'chargeback', 'reviewer-1')
  await page.goto(`/app/cases/${id}`)
  await expect(page.getByRole('heading', { name: 'Resolution' })).toBeVisible()
  await shoot(page, 'processor-chargeback', info.project.name)
})

test('processor case: an unknown status, with its evidence', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  const id = await processorCase(page.request, 'processor_status_unknown')
  await page.goto(`/app/cases/${id}`)
  await expect(page.getByRole('heading', { name: 'Evidence' })).toBeVisible()
  await shoot(page, 'processor-unknown-status', info.project.name, true)
})

test('processors, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/processors')
  await page.getByRole('button', { name: /Aeropay-shaped example/ }).click()
  await expect(page.getByText('Built from public documentation, not a partnership')).toBeVisible()
  await shoot(page, 'processors', info.project.name)
})

test('a withdrawal blocked by an unknown word links to its case', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  const ops = { Authorization: `Bearer ${await token(page.request, 'ops-admin')}` }
  const statusCase = await processorCase(page.request, 'processor_status_unknown')
  const detail = await (await page.request.get(`/cases/${statusCase}`, { headers: ops })).json()
  const blocked = detail.processor.links.find((l: { case_type: string }) => l.case_type === 'withdrawal')
  await page.goto(`/app/cases/${blocked.case_id}`)
  const link = page.getByRole('link', { name: /Unknown processor status/ })
  await expect(link).toBeVisible()
  await expect(page.getByRole('heading', { name: 'AI summary' })).toHaveCount(0)
  await shoot(page, 'withdrawal-blocked-by-status', info.project.name)
  await link.click()
  await expect(page.getByRole('heading', { name: 'Status word nobody has mapped' })).toBeVisible()
})

// Account actions: proposes what the screens need through the API, so a fresh database works.
type Action = { id: string; action: string; flag: string | null; status: string; customer_id: string; category: string; write_back_state: string | null }

async function as(request: APIRequestContext, user: string) {
  return { Authorization: `Bearer ${await token(request, user)}` }
}

// A withdrawal case per customer not yet used for an action, oldest first.
// `lane` keeps parallel runs (one per viewport) on different customers.
async function freshCase(request: APIRequestContext, skip: Set<string>, lane = 0): Promise<{ id: string; customer_id: string }> {
  const rows: (Row & { customer_id: string })[] = await (await request.get('/cases?case_type=withdrawal&limit=100', { headers: await as(request, 'ops-admin') })).json()
  const unused = [...new Map(rows.filter((r) => r.customer_id && !skip.has(r.customer_id)).map((r) => [r.customer_id, r])).values()]
  const row = unused[lane]
  if (!row) throw new Error('no withdrawal case left to propose from: press Load new data in the demo console')
  return row
}

async function actions(request: APIRequestContext): Promise<Action[]> {
  return (await request.get('/account-actions?state=all', { headers: await as(request, 'ops-admin') })).json()
}

// An open action with a named approver (Compliance), proposed by reviewer-1. Fresh for a test
// that claims it, so the two viewport runs never race for one action.
async function namedAction(request: APIRequestContext, fresh = false, lane = 0): Promise<string> {
  const all = await actions(request)
  const open = all.find((a) => a.status === 'proposed' && a.category !== 'standard' && a.category !== 'withdrawals')
  if (open && !fresh) return open.id
  const c = await freshCase(request, new Set(all.map((a) => a.customer_id)), lane)
  const response = await request.post(`/cases/${c.id}/account-actions`, {
    headers: await as(request, 'reviewer-1'),
    data: { action: 'add_flag', flag: 'self_excluded', reason: 'Customer asked support to be excluded for six months.' },
  })
  return (await response.json()).action_id
}

// A write-back that failed because the account closed in the admin between approval and write-back.
async function failedWriteBack(request: APIRequestContext, lane = 0): Promise<string> {
  const ops = await as(request, 'ops-admin')
  const all = await actions(request)
  for (const a of all.filter((x) => x.write_back_state === 'customer_closed')) {
    const page = await (await request.get(`/account-actions/${a.id}`, { headers: ops })).json()
    if (page.write_back?.failed_case_id) return page.write_back.failed_case_id
  }
  const c = await freshCase(request, new Set(all.map((a) => a.customer_id)), lane)
  const proposed = await (await request.post(`/cases/${c.id}/account-actions`, {
    headers: await as(request, 'reviewer-1'), data: { action: 'add_note', note: 'Asked for proof of address.', reason: 'Address mismatch.' },
  })).json()
  await request.post(`/demo/admin-sim/accounts/${encodeURIComponent(c.customer_id)}/close`)
  const approver = proposed.category === 'standard' ? 'reviewer-2' : 'compliance-analyst'
  const headers = await as(request, approver)
  await request.post(`/account-actions/${proposed.action_id}/claim`, { headers })
  const page = await (await request.get(`/account-actions/${proposed.action_id}`, { headers })).json()
  await request.post(`/account-actions/${proposed.action_id}/decision`, { headers, data: { outcome: 'approve', evidence_hash: page.evidence_hash, note: 'Checked.' } })
  // The worker runs every 5 s; wait for its confirmed answer, never assume it.
  for (let i = 0; i < 20; i++) {
    const after = await (await request.get(`/account-actions/${proposed.action_id}`, { headers: ops })).json()
    if (after.write_back?.failed_case_id) return after.write_back.failed_case_id
    await new Promise((r) => setTimeout(r, 1000))
  }
  throw new Error('the write-back did not fail on a closed account')
}

test('account actions, as ops', async ({ page }, info) => {
  await namedAction(page.request)
  await viewAs(page, 'ops-admin')
  await page.goto('/app/account-actions')
  await expect(page.getByRole('heading', { name: 'Account actions' })).toBeVisible()
  await shoot(page, 'account-actions', info.project.name)
})

test('an action needing a named approver, as a reviewer who may not approve it', async ({ page }, info) => {
  const id = await namedAction(page.request)
  await viewAs(page, 'reviewer-2')
  await page.goto(`/app/account-actions/${id}`)
  await expect(page.getByText('Named approver required')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Claim to decide' })).toHaveCount(0)
  await shoot(page, 'account-action', info.project.name)
})

test('an action, as Compliance deciding it', async ({ page }, info) => {
  const id = await namedAction(page.request, true, info.project.name === 'laptop-1024' ? 1 : 0)
  await viewAs(page, 'compliance-analyst')
  await page.goto(`/app/account-actions/${id}`)
  await page.getByRole('button', { name: 'Claim to decide' }).click()
  await expect(page.getByText('Add a note to enable Reject.')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Reject' })).toBeDisabled()
  await shoot(page, 'account-action-deciding', info.project.name)
})

test('a failed write-back, as ops', async ({ page }, info) => {
  const id = await failedWriteBack(page.request, info.project.name === 'laptop-1024' ? 3 : 2)
  await viewAs(page, 'ops-admin')
  await page.goto(`/app/write-back-failures/${id}`)
  await expect(page.getByText('The approval stays recorded')).toBeVisible()
  await shoot(page, 'write-back-failed', info.project.name)
})

test('proposing an action from a case', async ({ page }, info) => {
  const id = await caseToReview(page.request)
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/cases/${id}`)
  await page.getByRole('button', { name: 'Propose account action' }).click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Propose' })).toBeDisabled()
  await shoot(page, 'propose-action', info.project.name)
})

// A customer with no open alert, so repeated runs never stack alerts on one customer's
// withdrawals. `lane` keeps the two viewport runs, and each test's alerts, apart.
async function alertFreeCustomer(request: APIRequestContext, lane = 0): Promise<string> {
  const ops = await as(request, 'ops-admin')
  const rows: { customer_id: string }[] = await (await request.get('/cases?case_type=withdrawal&view=open&limit=100', { headers: ops })).json()
  const free: string[] = []
  for (const customer of [...new Set(rows.map((r) => r.customer_id).filter(Boolean))]) {
    const open: unknown[] = await (await request.get(`/cases?case_type=alert&view=open&limit=1&customer_id=${customer}`, { headers: ops })).json()
    if (open.length === 0) free.push(customer)
    if (free.length > lane) return free[lane]
  }
  throw new Error('no customer without an open alert: press Load new data in the demo console')
}

// A fresh alert through the demo's signed webhook; a unique title keeps it from grouping.
async function freshAlert(request: APIRequestContext, kind: string, customer: string, title: string, repeat = 1): Promise<string> {
  const response = await request.post('/demo/alerts', { data: { source: 'geocomply', kind, customer_id: customer, title: `${title} (${Date.now()})`, repeat } })
  return (await response.json()).response.case_id
}

test('alerts, as a reviewer', async ({ page }, info) => {
  const lane = info.project.name === 'desktop-1440' ? 0 : 3
  await freshAlert(page.request, 'self_exclusion', await alertFreeCustomer(page.request, lane), 'Self-excluded customer logged in')
  await freshAlert(page.request, 'velocity', await alertFreeCustomer(page.request, lane), '10 deposits in 5 minutes', 40)
  await freshAlert(page.request, 'chip_dumping', await alertFreeCustomer(page.request, lane), 'Suspected chip dumping at table 4')
  await viewAs(page, 'reviewer-1')
  await page.goto('/app/alerts')
  await expect(page.getByRole('heading', { name: 'Alerts', exact: true })).toBeVisible()
  await expect(page.getByText('unrecognised kind').first()).toBeVisible()
  await shoot(page, 'alerts', info.project.name)
})

test('an alert case, triaging', async ({ page }, info) => {
  const customer = await alertFreeCustomer(page.request, info.project.name === 'desktop-1440' ? 6 : 7)
  const id = await freshAlert(page.request, 'kyc_mismatch', customer, `Passport name differs, ${info.project.name}`)
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/alerts/${id}`)
  await page.getByRole('button', { name: 'Claim to triage' }).click()
  await expect(page.getByText('Choose an outcome.')).toBeVisible()
  await expect(page.getByText('What we know about the customer')).toBeVisible()
  await expect(page.getByRole('button', { name: 'Close the alert' })).toBeDisabled()
  await shoot(page, 'alert-case', info.project.name)
})

test('alert intake, as ops', async ({ page }, info) => {
  await page.request.post('/demo/alerts', { data: { source: 'sumsub', kind: 'kyc_mismatch', title: 'unsigned', unsigned: true } })
  await viewAs(page, 'ops-admin')
  await page.goto('/app/alert-intake')
  await expect(page.getByText('Alerts raised per kind, per day')).toBeVisible()
  await shoot(page, 'alert-intake', info.project.name)
})

test('alert severity, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/alert-severity')
  await expect(page.getByText('Change a severity or SLA first.')).toBeVisible()
  await shoot(page, 'alert-severity', info.project.name)
})

// Documents (step 8). Each run opens its own request on a customer no other test uses; `lane`
// keeps the two viewport runs apart.
type DocRequest = { id: string; customer_id: string; status: string; vendor: { request_id: string | null; state: string } }

async function docCustomers(request: APIRequestContext): Promise<Set<string>> {
  const queue = await (await request.get('/document-requests?state=all', { headers: await as(request, 'ops-admin') })).json()
  const used = new Set<string>(queue.items.map((r: DocRequest) => r.customer_id))
  for (const a of await actions(request)) used.add(a.customer_id)
  return used
}

async function docRequest(request: APIRequestContext, lane: number, documents: string[], propose = true): Promise<DocRequest> {
  const c = await freshCase(request, await docCustomers(request), lane)
  const created = await (await request.post(`/cases/${c.id}/document-requests`, {
    headers: await as(request, 'reviewer-1'),
    data: { documents, reason_code: 'restriction_review', reason: 'Restricted after a chargeback; confirm identity before lifting.', deadline_days: 7, propose_unrestrict: propose },
  })).json()
  return waitFor(request, created.request_id, (r) => r.vendor.request_id !== null)
}

// The worker runs every few seconds; wait for what it reports, never assume it.
async function waitFor(request: APIRequestContext, id: string, done: (r: DocRequest) => boolean): Promise<DocRequest> {
  const headers = await as(request, 'ops-admin')
  for (let i = 0; i < 90; i++) {
    const page = await (await request.get(`/document-requests/${id}`, { headers })).json()
    if (done(page.request)) return page.request
    await new Promise((r) => setTimeout(r, 1000))
  }
  throw new Error(`document request ${id} never got there`)
}

async function docsIn(request: APIRequestContext, r: DocRequest, results: Record<string, string>) {
  for (const [kind, result] of Object.entries(results)) {
    await request.post('/demo/kyc/upload', { data: { vendor_request_id: r.vendor.request_id, kind, result } })
  }
  return waitFor(request, r.id, (x) => x.status === 'received')
}

test('documents, as a reviewer', async ({ page }, info) => {
  const lane = info.project.name === 'desktop-1440' ? 0 : 1
  await docRequest(page.request, lane, ['photo_id', 'proof_of_address'])
  await viewAs(page, 'reviewer-1')
  await page.goto('/app/documents')
  await expect(page.getByRole('heading', { name: 'Documents', exact: true })).toBeVisible()
  await expect(page.getByText('Waiting on customer').first()).toBeVisible()
  await shoot(page, 'documents', info.project.name)
})

test('a document request, under review with a disagreement', async ({ page }, info) => {
  const lane = info.project.name === 'desktop-1440' ? 2 : 3
  const r = await docsIn(page.request, await docRequest(page.request, lane, ['photo_id', 'bank_statement']), { photo_id: 'passed', bank_statement: 'passed' })
  const headers = await as(page.request, 'reviewer-1')
  await page.request.post(`/document-requests/${r.id}/claim`, { headers })
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/documents/${r.id}`)
  await page.getByRole('button', { name: 'Name matches the account: pass' }).first().click()
  await page.getByRole('button', { name: 'Not expired (or recent enough): pass' }).click()
  await page.getByRole('button', { name: 'Bank account matches the payout method: fail' }).click()
  await page.getByLabel("What doesn't match?").fill('Statement is for an account ending 4410; payouts go to one ending 9921.')
  await page.getByRole('button', { name: 'Record fail' }).click()
  await expect(page.getByText('Overrules vendor')).toBeVisible()
  await expect(page.getByText('Customer messages')).toBeVisible()
  await shoot(page, 'document-review', info.project.name, true)
})

test('a document request, waiting on a vendor that is down', async ({ page }, info) => {
  const lane = info.project.name === 'desktop-1440' ? 4 : 5
  await page.request.post('/demo/kyc/down', { data: { vendor: true } })
  try {
    const c = await freshCase(page.request, await docCustomers(page.request), lane)
    const created = await (await page.request.post(`/cases/${c.id}/document-requests`, {
      headers: await as(page.request, 'reviewer-1'),
      data: { documents: ['selfie'], reason_code: 'kyc_refresh', reason: 'Periodic KYC refresh.', deadline_days: 3 },
    })).json()
    await waitFor(page.request, created.request_id, (r) => r.vendor.state === 'unreachable')
    await viewAs(page, 'reviewer-1')
    await page.goto(`/app/documents/${created.request_id}`)
    await expect(page.getByText(/isn't answering/)).toBeVisible()
    await shoot(page, 'document-vendor-down', info.project.name)
  } finally {
    await page.request.post('/demo/kyc/down', { data: { vendor: false } })
  }
})

test('an expired request, as the risk lead', async ({ page }, info) => {
  const lane = info.project.name === 'desktop-1440' ? 6 : 7
  const r = await docRequest(page.request, lane, ['proof_of_address'], false)
  await page.request.post(`/demo/kyc/requests/${r.id}/deadline-passed`)
  const expired = await waitFor(page.request, r.id, (x) => x.status === 'expired') as DocRequest & { overdue_case_id: string }
  const ops = await as(page.request, 'ops-admin')
  await page.request.post(`/document-tasks/${expired.overdue_case_id}/claim`, { headers: ops })
  await viewAs(page, 'ops-admin')
  await page.goto(`/app/document-tasks/${expired.overdue_case_id}`)
  await expect(page.getByText("The customer didn't send everything in time")).toBeVisible()
  await expect(page.getByRole('button', { name: 'Record' })).toBeDisabled()
  await shoot(page, 'document-task', info.project.name)
})

test('requesting documents from a case', async ({ page }, info) => {
  const id = await caseToReview(page.request)
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/cases/${id}`)
  await page.getByRole('button', { name: 'Request documents' }).click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.getByLabel('Photo ID').check()
  await expect(page.getByRole('button', { name: 'Request', exact: true })).toBeDisabled()
  await shoot(page, 'request-documents', info.project.name)
})

test('customer message templates, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/procedures')
  const section = page.getByRole('heading', { name: 'Customer messages' })
  await section.scrollIntoViewIfNeeded()
  await expect(page.getByText('Edit the wording to publish.')).toBeVisible()
  await shoot(page, 'message-templates', info.project.name)
})

// Trade reviews (step 9). Each test plants its own scenario through the demo's trading platform,
// on customers with no open review, so the two viewport runs never share a case.
async function plantTrades(request: APIRequestContext, scenario: string): Promise<{ customers: string[]; opened: string[]; market_id: string }> {
  const answer = await (await request.post('/demo/trades', { data: { scenario } })).json()
  return { customers: answer.customers, opened: answer.response?.trade_reviews?.opened ?? [], market_id: answer.market_id }
}

test('trade reviews, as a reviewer', async ({ page }, info) => {
  await plantTrades(page.request, 'big_stake')
  await plantTrades(page.request, 'promo_churn')
  await viewAs(page, 'reviewer-1')
  await page.goto('/app/trade-reviews')
  await expect(page.getByRole('heading', { name: 'Trade reviews', exact: true })).toBeVisible()
  await expect(page.getByText('Promo turnover not met').first()).toBeVisible()
  await shoot(page, 'trade-reviews', info.project.name)
})

test('a trade review: promo churn, deciding to void the promo', async ({ page }, info) => {
  const { opened } = await plantTrades(page.request, 'promo_churn')
  await page.request.post(`/trade-reviews/${opened[0]}/claim`, { headers: await as(page.request, 'reviewer-1') })
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/trade-reviews/${opened[0]}`)
  await expect(page.getByText('What the checks found')).toBeVisible()
  await page.getByRole('combobox', { name: 'Outcome' }).click()
  await page.getByRole('option', { name: /Void the promo bonus/ }).click()
  await expect(page.getByRole('combobox', { name: 'Bonus to void' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Record decision' })).toBeDisabled()
  await shoot(page, 'trade-review-churn', info.project.name, true)
})

test('a trade review: five linked accounts, one shared view', async ({ page }, info) => {
  const { opened } = await plantTrades(page.request, 'linked_ring')
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/trade-reviews/${opened[0]}`)
  await expect(page.getByRole('region', { name: 'Linked accounts' })).toBeVisible()
  await expect(page.getByText('linked with 4 other accounts')).toBeVisible()
  await shoot(page, 'trade-review-ring', info.project.name, true)
})

test('a trade review escalated to ops', async ({ page }, info) => {
  const { opened } = await plantTrades(page.request, 'big_stake')
  const reviewer = await as(page.request, 'reviewer-1')
  await page.request.post(`/trade-reviews/${opened[0]}/claim`, { headers: reviewer })
  await page.request.post(`/trade-reviews/${opened[0]}/escalate`, { headers: reviewer, data: { owner_id: 'ops-admin', note: 'Stake is 50x usual; please decide whether to restrict.' } })
  await viewAs(page, 'ops-admin')
  await page.goto(`/app/trade-reviews/${opened[0]}`)
  await expect(page.getByText('Escalated to ops').first()).toBeVisible()
  await expect(page.getByText('Slack notice')).toBeVisible()
  await shoot(page, 'trade-review-escalated', info.project.name)
})

test('trade rules, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/trade-rules')
  await expect(page.getByText('Change a threshold to publish.')).toBeVisible()
  await shoot(page, 'trade-rules', info.project.name)
})

// The agent (step 10): its suggestion below the evidence, and its month for ops.
test('a held withdrawal with the agent suggestion', async ({ page }, info) => {
  const id = await caseToReview(page.request)
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/cases/${id}`)
  const panel = page.getByRole('region', { name: 'Agent suggestion' })
  await panel.scrollIntoViewIfNeeded()
  await expect(panel.getByText('You decide')).toBeVisible()
  // A next step, the template, or a proposal hidden because the checks don't allow it (an older
  // run that proposed something harsher than the recommendation).
  await expect(panel.getByText('Suggested next step', { exact: false })
    .or(panel.getByText('Template summary', { exact: false }))
    .or(panel.getByText("isn't an action the procedure allows here", { exact: false })).first()).toBeVisible({ timeout: 30_000 })
  await shoot(page, 'agent-withdrawal', info.project.name, true)
})

test('a trade review with the agent suggestion', async ({ page }, info) => {
  const { opened } = await plantTrades(page.request, 'promo_churn')
  await viewAs(page, 'reviewer-1')
  await page.goto(`/app/trade-reviews/${opened[0]}`)
  const panel = page.getByRole('region', { name: 'Agent suggestion' })
  await expect(panel.getByText('Suggested next step', { exact: false })).toBeVisible({ timeout: 30_000 })
  await panel.scrollIntoViewIfNeeded()
  await shoot(page, 'agent-trade-review', info.project.name)
})

test('the agent, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/agent')
  await expect(page.getByText("This month's spend")).toBeVisible()
  await shoot(page, 'agent-metrics', info.project.name)
})

test('accounts, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/accounts')
  await expect(page.getByRole('heading', { name: 'Accounts' })).toBeVisible()
  await shoot(page, 'accounts', info.project.name)
})

// A pilot signs in with a password and a code: the page as it shows when sign-in is on.
test('sign-in, on a pilot', async ({ page }, info) => {
  await page.route('**/auth/config', (route) => route.fulfill({ json: { mode: 'password_mfa' } }))
  await page.goto('/app/')
  await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible()
  await shoot(page, 'sign-in', info.project.name)
})

// Cases held by the same unrecognised word are one cause: choosing it lists only its cases.
test('the queue groups unrecognised values by cause', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/')
  await page.waitForLoadState('networkidle')
  const panel = page.getByRole('button', { name: 'See causes' })
  if (await panel.count() === 0) test.skip(true, 'no unrecognised values in this data: load a batch')
  await panel.click()
  await page.getByRole('button', { name: 'Show these cases' }).first().click()
  await expect(page.getByRole('button', { name: 'Show every case' })).toBeVisible()
  await shoot(page, 'queue-by-cause', info.project.name)
})

// The queue fetches one page, one token and no route the role can't use.
test('the queue loads one page, one token and nothing refused', async ({ page }) => {
  const errors: string[] = []
  const calls: string[] = []
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()) })
  page.on('request', (r) => { const u = new URL(r.url()); if (!u.pathname.startsWith('/app')) calls.push(u.pathname + u.search) })
  await viewAs(page, 'reviewer-1')
  await page.goto('/app/')
  await page.waitForLoadState('networkidle')
  expect(errors).toEqual([])
  expect(calls.filter((c) => c.startsWith('/demo/token')).length).toBe(1)
  expect(calls.filter((c) => c.startsWith('/cases?')).every((c) => c.includes('limit=50') || c.includes('limit=1'))).toBe(true)
  expect(calls.some((c) => c.startsWith('/policies'))).toBe(false)
})

// Every partner, live, simulated or off, and when each last worked.
test('integrations, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/integrations')
  await expect(page.getByRole('heading', { name: 'Integrations' })).toBeVisible()
  await expect(page.getByRole('region', { name: 'They send to us' }).getByText('Customer data (snapshots)')).toBeVisible()
  await expect(page.getByRole('region', { name: 'We call them' }).getByText('Operator admin (account actions)')).toBeVisible()
  // The demo's admin, vendor and helpdesk are simulators, and the page says so.
  await expect(page.getByText(/simulated: not the operator's real system/)).toBeVisible()
  await shoot(page, 'integrations', info.project.name, true)
})

// A key for one of the operator's systems: shown once, then only its prefix; revoking ends it.
test('an API key issued and revoked, as ops', async ({ page }, info) => {
  await viewAs(page, 'ops-admin')
  await page.goto('/app/settings/accounts')
  const system = `wallet-${Math.random().toString(36).slice(2, 10)}`
  await page.getByRole('textbox', { name: 'System' }).fill(system)
  await page.getByRole('textbox', { name: 'What uses it' }).fill('Production wallet')
  await page.getByRole('button', { name: 'Issue key' }).click()
  const key = page.getByLabel('The new key')
  await expect(key).toHaveText(/^prk_/)
  const issued = (await key.textContent()) ?? ''
  // The key works for the platform's own routes, and only them.
  const snapshot = { full_name: 'Key Test', kyc_status: 'verified', account_status: 'active', balance_cents: 0, created_at: '2026-01-01T00:00:00Z' }
  const auth = { Authorization: `Bearer ${issued}` }
  expect((await page.request.put(`/ingest/customers/${system}-c1`, { headers: auth, data: snapshot })).status()).toBe(200)
  expect((await page.request.get('/reviewer/queue', { headers: auth })).status()).toBe(403)
  await shoot(page, 'api-key-issued', info.project.name)
  await page.getByRole('button', { name: 'Done' }).click()
  await expect(page.getByLabel('The new key')).toHaveCount(0)
  // Revoking asks first (a browser confirm), then the key is refused.
  page.once('dialog', (d) => d.accept())
  const row = page.getByRole('row').filter({ hasText: system })
  await row.getByRole('button', { name: /^Revoke prk_/ }).click()
  await expect(row.getByText(/^Revoked/)).toBeVisible()
  expect((await page.request.put(`/ingest/customers/${system}-c1`, { headers: auth, data: snapshot })).status()).toBe(401)
})
