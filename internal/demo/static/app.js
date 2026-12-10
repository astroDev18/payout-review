// The demo console. It holds no rules of its own: every panel renders what one or more real
// API calls returned, and every call is listed in the "API calls" drawer.
"use strict";

const USERS = {
  reviewer: "reviewer-1",
  ops: "ops-admin",
  compliance: "compliance-analyst",
  support: "support-agent",
};
const CHECK_TITLES = {
  account_standing: "Account standing",
  source_of_funds: "Source of funds",
  winnings_settled: "Winnings settled",
  balance_integrity: "Balance matches ledger",
  funds_reserved: "Funds reserved by wallet",
  payout_destination: "Payout destination",
  name_match: "Name on payout method",
  deposit_then_withdraw: "Deposit, then straight out",
  linked_accounts: "Shared card, bank or device",
  velocity: "Size and speed",
  bonus_wagering: "Bonus wagering",
  risk_alerts: "Open risk alerts",
};
// Plain words for each reason code, for people rather than machines.
const REASON_LABELS = {
  unrecognized_state: "Unrecognized status: blocked until checked",
  check_failed_to_run: "A check couldn't run: blocked",
  kyc_not_verified: "Identity not verified",
  account_on_hold: "Account on hold",
  account_suspended: "Account suspended",
  account_closed_for_fraud: "Account closed for fraud",
  deposit_pending: "Funding deposit not settled",
  deposit_reversed: "Funding deposit reversed",
  deposit_charged_back: "Funding deposit charged back",
  winnings_from_unsettled_bet: "Winnings from an unsettled bet",
  winnings_without_bet: "Winnings with no matching bet",
  balance_ledger_mismatch: "Balance doesn't match the ledger",
  funds_not_reserved: "Wallet hasn't reserved the funds",
  reservation_amount_mismatch: "Reserved amount is wrong",
  reservation_released: "Reserve already released",
  insufficient_funds: "Not enough funds",
  payout_method_not_owned: "Payout method belongs to someone else",
  payout_method_never_deposited: "Never deposited from this method",
  payout_method_new: "Payout method is brand new",
  payout_name_mismatch: "Name on method doesn't match",
  business_account_unverified: "Business account, owner unconfirmed",
  deposit_then_withdraw: "Deposited and withdrawn with little play",
  linked_accounts: "Shares a card, bank or device",
  withdrawal_above_limit: "Above the review limit",
  rapid_withdrawals: "Too many withdrawals in 24h",
  unusual_amount: "Far above their usual payout",
  possible_structuring: "Several just under the limit",
  bonus_wagering_incomplete: "Bonus wagering not met",
  open_risk_alert: "Open alert from another risk system",
};
// One fact that explains several reasons: shown once, with the reasons it explains beneath it.
// Presentation only; every reason still comes from the API unchanged.
const ROOT_CAUSES = [
  {
    root: "payout_method_not_owned",
    explains: ["payout_method_never_deposited", "payout_name_mismatch", "linked_accounts"],
    title: "The payout card belongs to another customer",
  },
];
// Display only: the real overdue rule is policy.QueueOverdueAfter, applied by /ops/workload.
const QUEUE_SLA_MINUTES = 120;

const state = {
  tokens: new Map(),
  evalReport: null,
  labels: new Map(), // external_reference -> eval row (scenario and ground truth)
  reveal: false,
  selectedId: null,
  deskList: "queue",
  sort: "oldest",
  filter: "",
  lastList: [],
  lastResult: null,
  lastEventId: null,
  calls: 0,
};

// ---------- HTML helpers: every dynamic value goes through esc(). ----------

function esc(value) {
  return String(value ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
}
function usd(cents) {
  return (cents / 100).toLocaleString("en-US", { style: "currency", currency: "USD" });
}
function when(iso) {
  return new Date(iso).toLocaleString();
}
function day(iso) {
  return new Date(iso).toLocaleDateString();
}
function waited(iso) {
  const minutes = Math.max(0, Math.round((Date.now() - new Date(iso)) / 60000));
  return minutes < 60 ? `${minutes}m` : `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}
function pill(kind, text = kind, extraClass = "") {
  return `<span class="pill ${esc(kind)} ${esc(extraClass)}">${esc(text)}</span>`;
}
function reasonLabel(code) {
  return REASON_LABELS[code] ?? code.replaceAll("_", " ");
}
function scenarioName(row) {
  return row.scenario.replaceAll("_", " ");
}
function json(value) {
  return `<pre>${esc(JSON.stringify(value, null, 2))}</pre>`;
}
const main = () => document.getElementById("main");

// ---------- Talking to the API ----------

async function token(user) {
  if (!state.tokens.has(user)) {
    const response = await fetch(`/demo/token?user=${encodeURIComponent(user)}`);
    if (!response.ok) throw new Error(`no demo token for ${user}`);
    state.tokens.set(user, (await response.json()).token);
  }
  return state.tokens.get(user);
}

async function call(user, method, path, body) {
  const started = performance.now();
  const response = await fetch(path, {
    method,
    headers: { Authorization: `Bearer ${await token(user)}`, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  const parsed = text ? JSON.parse(text) : null;
  logCall({ user, method, path, body, status: response.status, response: parsed, ms: Math.round(performance.now() - started) });
  return { status: response.status, body: parsed };
}

async function simulateProvider(withdrawalId, status, eventId) {
  const response = await fetch("/demo/provider-events", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ withdrawal_id: withdrawalId, status, event_id: eventId ?? "" }),
  });
  const result = await response.json();
  logCall({ user: "payment provider (HMAC-signed)", method: "POST", path: "/provider/events", body: result.sent, status: result.status, response: result.response, ms: 0 });
  return result;
}

function logCall(entry) {
  state.calls += 1;
  document.getElementById("log-count").textContent = state.calls;
  const item = document.createElement("li");
  const family = `http${String(entry.status)[0]}`;
  item.innerHTML = `
    <details>
      <summary>${pill(family, entry.status)} <code>${esc(entry.method)} ${esc(entry.path)}</code>
        <span class="muted">as ${esc(entry.user)}${entry.ms ? ` · ${entry.ms} ms` : ""}</span></summary>
      ${entry.body !== undefined ? `<div class="small muted">Request</div>${json(entry.body)}` : ""}
      <div class="small muted">Response</div>${json(entry.response)}
    </details>`;
  document.getElementById("log-list").prepend(item);
}

// ---------- Eval report: the planted answers, for the scoreboard and the reveal toggle ----------

async function loadEval() {
  if (state.evalReport) return state.evalReport;
  const response = await fetch("/demo/eval.json");
  if (!response.ok) return null;
  state.evalReport = await response.json();
  for (const row of state.evalReport.withdrawals) state.labels.set(row.external_reference, row);
  document.getElementById("batch-label").innerHTML =
    `Batch <code>${esc(state.evalReport.batch)}</code> · ${state.evalReport.summary.withdrawals} withdrawals`;
  return state.evalReport;
}

// Only the current batch is shown; earlier batches stay on record, because history is append-only.
function inBatch(withdrawal) {
  return Boolean(state.evalReport) && withdrawal.external_reference.startsWith(`${state.evalReport.batch}-`);
}

async function loadNewBatch() {
  const button = document.getElementById("load-batch");
  button.disabled = true;
  button.innerHTML = `<span class="spinner"></span> Generating…`;
  try {
    const response = await fetch("/demo/batches", { method: "POST" });
    if (!response.ok) throw new Error((await response.json().catch(() => ({}))).error ?? `the generator answered ${response.status}`);
    state.evalReport = null;
    state.labels.clear();
    state.selectedId = null;
    state.lastResult = null;
    await loadEval();
    await route();
  } catch (error) {
    main().insertAdjacentHTML("afterbegin", `<div class="banner error" style="margin-bottom:1rem">Could not load new data: ${esc(error.message)}</div>`);
  } finally {
    button.disabled = false;
    button.textContent = "Load new data";
  }
}

// ---------- Scoreboard ----------

async function renderScoreboard() {
  const report = await loadEval();
  if (!report) {
    main().innerHTML = `<div class="card empty">
      <h2>No batch to show</h2>
      <p>The data generator isn't answering, or hasn't made a batch yet. Press <b>Load new data</b>;
      if that fails too, check that the generator service is running.</p></div>`;
    return;
  }
  const s = report.summary;
  const shadow = report.shadow;
  const truth = new Map(report.withdrawals.map((w) => [w.external_reference, w]));
  const looser = shadow.disagreements.filter((d) => d.recommendation === "approve");
  const stricter = shadow.disagreements.filter((d) => d.human_decision === "approve");
  const scenariosOf = (list) => [...new Set(list.map((d) => scenarioName(truth.get(d.external_reference))))];

  main().innerHTML = `
    <div class="stack">
      ${guidedDemo()}
      <div>
        <h2>Batch ${esc(report.batch)}: ${s.withdrawals} random withdrawals across ${s.scenarios} kinds of problem</h2>
        <p class="lede">A separate generator drew random customers and histories, planted one known problem in each, and
        wrote down the right answer before sending the withdrawals through the public API. The service never sees the
        answers. Press <b>Load new data</b> for a different random batch. Generated ${esc(when(report.generated_at))}; seed ${esc(report.seed)}.</p>
      </div>
      <div class="kpis">
        <div class="kpi hero"><div class="value">${s.false_approvals}</div><div class="label">False approvals: the service said "approve" when the answer was hold or reject</div></div>
        <div class="kpi"><div class="value">${s.exact_matches}/${s.withdrawals}</div><div class="label">Matched exactly: the decision, every reason, and the SAR flag</div></div>
        <div class="kpi"><div class="value">${s.sar_flagged}/${s.sar_expected}</div><div class="label">Flagged for a possible Suspicious Activity Report</div></div>
        <div class="kpi"><div class="value">${stricter.length}</div><div class="label">Withdrawals a (planted) human approved that the service would have stopped</div></div>
        <div class="kpi"><div class="value">${looser.length}</div><div class="label">Withdrawals the service would approve that a (planted) human held</div></div>
      </div>
      <div class="card caveat">
        <h3>What these numbers prove, and what they don't</h3>
        <ul>
          <li><b>They prove the code does what the rules say.</b> We wrote the rules, planted cases for them, and the
          service handled all ${s.withdrawals} exactly as written, including unknown statuses, which always block approval.</li>
          <li><b>They don't prove the rules match how your team decides.</b> That needs your real history. Shadow mode below
          is how we'd measure it: score your past withdrawals, read-only, and compare with what your reviewers did.</li>
          <li><b>The "human" decisions here are planted too.</b> ${stricter.length} are deliberate mis-approvals and
          ${looser.length} are over-cautious holds, so the shadow figures show the mechanism, not real accuracy.</li>
        </ul>
      </div>
      <div class="grid-2">
        <div class="card">
          <h3>Decisions vs the right answer</h3>
          <p class="muted small">Rows: the right answer. Columns: what the service recommended. Anything off the green diagonal would be a mistake; a red cell would be a false approval.</p>
          ${matrix(report.confusion)}
        </div>
        <div class="card">
          <h3>Shadow mode: scoring past decisions, read-only</h3>
          <p class="muted small">Runs in a read-only database transaction, so it can't change anything.</p>
          <table>
            <tr><td>Scored</td><td><b>${shadow.scored}</b></td></tr>
            <tr><td>Same call as the (planted) human</td><td><b>${shadow.agreed}</b> <span class="muted small">(${esc(shadow.agreement_percent)} against planted decisions, so not an accuracy figure)</span></td></tr>
            <tr><td>Service stricter: human approved, service would stop</td><td><b>${stricter.length}</b><div class="small muted">${esc(scenariosOf(stricter).join(", "))}</div></td></tr>
            <tr><td>Service looser: service would approve what a human held</td><td><b>${looser.length}</b><div class="small muted">${looser.length ? `${esc(scenariosOf(looser).join(", "))}. Looser is the riskier direction, so look here first.${scenariosOf(looser).includes("name reordered") ? ' "Name reordered" is the same name written "Last, First", which the service matches and the planted human held.' : ""}` : "None in this batch."}</div></td></tr>
          </table>
        </div>
      </div>
      <div class="card legend">
        <h3>Reading this page</h3>
        <ul>
          <li><b>Approve / hold / reject</b> is the service's recommendation. A person always makes the final call.</li>
          <li><b>Blocks approval</b> (a hard stop) means no reviewer can approve, even with a note: a balance that doesn't add up, a charged-back deposit, an unrecognized status.</li>
          <li><b>Reviewer can override</b> means a reviewer may approve with a written reason, for example a known nickname on a card.</li>
          <li><b>SAR</b> is a Suspicious Activity Report, which US-regulated operators file with FinCEN when they suspect laundering, fraud or structuring. The service only <i>flags</i> a case for Compliance; a person decides whether to file.</li>
        </ul>
      </div>
      <div class="card">
        <div class="section-title"><h3>Every scenario</h3><span class="muted small">Click one to open it on the review desk</span></div>
        ${scenarioTable(report.withdrawals)}
      </div>
    </div>`;
  wireGuidedDemo();
  main().querySelectorAll("tr[data-id]").forEach((row) =>
    row.addEventListener("click", () => openOnDesk(row.dataset.id)));
}

function guidedDemo() {
  return `<div class="card">
    <h3>Five-minute demo</h3>
    <div class="steps">
      <div class="step"><span class="n">1</span><b>A case that must not pay</b><span class="small muted">The generator picked one with a hard stop. Claim it and press Approve.</span>
        <button class="btn" data-guide="hard_stop">Open it</button></div>
      <div class="step"><span class="n">2</span><b>Watch it refuse</b><span class="small muted">The API blocks the approval and says why, even with a note. Reject it instead.</span></div>
      <div class="step"><span class="n">3</span><b>A clean case</b><span class="small muted">Every check passes. A person still has to approve it.</span>
        <button class="btn" data-guide="clean">Open it</button></div>
      <div class="step"><span class="n">4</span><b>Paid only when the provider says so</b><span class="small muted">After approving, open "Audit &amp; provider" and send "paid".</span></div>
    </div>
  </div>`;
}

function wireGuidedDemo() {
  main().querySelectorAll("[data-guide]").forEach((button) => button.addEventListener("click", () => {
    openOnDesk(state.evalReport.guide[button.dataset.guide]);
  }));
}

function matrix(confusion) {
  const outcomes = ["approve", "hold", "reject"];
  const cells = (expected) => outcomes.map((actual) => {
    const count = confusion[expected][actual];
    const css = expected === actual ? "diag" : actual === "approve" && count > 0 ? "danger" : "";
    return `<td class="${css}">${count}</td>`;
  }).join("");
  return `<table class="matrix">
    <tr><th></th>${outcomes.map((o) => `<th>${pill(o)}</th>`).join("")}</tr>
    ${outcomes.map((e) => `<tr><th>${pill(e)}</th>${cells(e)}</tr>`).join("")}
  </table>`;
}

function scenarioTable(rows) {
  const byScenario = new Map();
  for (const row of rows) {
    if (!byScenario.has(row.scenario)) byScenario.set(row.scenario, []);
    byScenario.get(row.scenario).push(row);
  }
  const body = [...byScenario.values()].map((copies) => {
    const first = copies[0];
    const allExact = copies.every((c) => c.problems.length === 0);
    return `<tr class="clickable" data-id="${esc(first.id)}">
      <td class="scenario">${esc(scenarioName(first))}</td>
      <td>${pill(first.expected)}</td>
      <td><span class="dots">${copies.map((c) => `<span class="dot ${esc(c.recommendation)}" title="${esc(c.recommendation)}"></span>`).join("")}</span></td>
      <td class="small">${first.expected_reasons.map(reasonLabel).map(esc).join("; ") || '<span class="muted">nothing wrong</span>'}</td>
      <td>${first.sar_expected ? pill("sar", "SAR flag") : ""}</td>
      <td>${pill(first.human_decision, `human: ${first.human_decision}`)}</td>
      <td>${allExact ? pill("ok", "✓ exact") : pill("reject", "mismatch")}</td>
    </tr>`;
  }).join("");
  return `<table><tr><th>Scenario</th><th>Right answer</th><th>Service, 3 runs</th><th>Reasons it should give</th><th></th><th>Planted human</th><th></th></tr>${body}</table>`;
}

// ---------- Review desk ----------

function openOnDesk(id) {
  state.selectedId = id;
  state.lastResult = null;
  if (location.hash === "#desk") route(); // Already there: hashchange won't fire.
  else location.hash = "#desk";
}

async function renderDesk() {
  await loadEval();
  main().innerHTML = `
    <div class="desk">
      <div class="card" style="padding:0">
        <div class="list-controls">
          <div class="segmented">
            <button data-list="queue" title="Everything in this batch waiting to be claimed">Queue</button>
            <button data-list="demo" title="One case of each kind in this batch">One of each</button>
            <button data-list="mine">Mine</button>
            <button data-list="all">All</button>
          </div>
          <div class="sorters">Sort
            <select id="sort">
              <option value="oldest">Customer waiting longest</option>
              <option value="amount">Largest amount</option>
            </select>
          </div>
          <input type="search" id="filter" placeholder="Filter by reference, customer or status" value="${esc(state.filter)}">
        </div>
        <div class="list" id="list"><div class="empty">Loading…</div></div>
      </div>
      <div id="detail" class="stack"><div class="card empty">Pick a withdrawal on the left, or use the five-minute demo on the scoreboard.</div></div>
    </div>`;
  main().querySelectorAll("[data-list]").forEach((button) => {
    button.classList.toggle("active", button.dataset.list === state.deskList);
    button.addEventListener("click", () => { state.deskList = button.dataset.list; renderDesk(); });
  });
  const sort = document.getElementById("sort");
  sort.value = state.sort;
  sort.addEventListener("change", () => { state.sort = sort.value; paintList(state.lastList); });
  document.getElementById("filter").addEventListener("input", (event) => {
    state.filter = event.target.value;
    paintList(state.lastList);
  });
  state.lastList = await loadList();
  paintList(state.lastList);
  if (state.selectedId) await renderDetail(state.selectedId);
}

async function loadList() {
  const fetchPage = (offset) => {
    if (state.deskList === "mine") return call(USERS.reviewer, "GET", `/reviewer/withdrawals?limit=100&offset=${offset}`);
    if (state.deskList === "queue") return call(USERS.reviewer, "GET", `/reviewer/queue?limit=100&offset=${offset}`);
    // "All" and "one of each" read every withdrawal, so a case stays listed after you act on it.
    return call(USERS.ops, "GET", `/ops/withdrawals?limit=100&offset=${offset}`);
  };
  const results = [];
  for (let offset = 0; offset <= 1000; offset += 100) {
    const page = (await fetchPage(offset)).body ?? [];
    results.push(...page.filter(inBatch));
    if (page.length < 100) break;
  }
  if (state.deskList !== "demo") return results;
  // One case of each kind present in this batch, preferring one this reviewer can act on.
  const actionable = (w) => w.status === "queued" || w.reviewer_id === USERS.reviewer;
  const byScenario = new Map();
  for (const w of results) {
    const scenario = state.labels.get(w.external_reference)?.scenario;
    const current = byScenario.get(scenario);
    if (!current || (!actionable(current) && actionable(w))) byScenario.set(scenario, w);
  }
  return [...byScenario.values()];
}

function paintList(items) {
  const needle = state.filter.toLowerCase();
  const visible = items.filter((w) => {
    const label = state.reveal ? state.labels.get(w.external_reference)?.scenario : "";
    return !needle || [label, w.external_reference, w.customer_id, w.status].join(" ").toLowerCase().includes(needle);
  });
  visible.sort(state.sort === "amount"
    ? (a, b) => b.amount_cents - a.amount_cents
    : (a, b) => new Date(a.customer_requested_at) - new Date(b.customer_requested_at));
  const list = document.getElementById("list");
  if (!visible.length) {
    list.innerHTML = `<div class="empty">Nothing here.</div>`;
    return;
  }
  const groups = ["reject", "hold", "approve"].map((outcome) => [outcome, visible.filter((w) => w.recommendation === outcome)]);
  list.innerHTML = groups.filter(([, rows]) => rows.length).map(([outcome, rows]) => `
    <div class="group-head"><span>Recommended ${esc(outcome)}</span><span>${rows.length}</span></div>
    ${rows.map(listItem).join("")}`).join("");
  list.querySelectorAll(".item").forEach((item) => item.addEventListener("click", () => {
    state.selectedId = item.dataset.id;
    state.lastResult = null;
    list.querySelectorAll(".item").forEach((i) => i.classList.toggle("selected", i === item));
    renderDetail(item.dataset.id);
  }));
}

function listItem(w) {
  const label = state.labels.get(w.external_reference);
  const overdue = w.status === "queued" && (Date.now() - new Date(w.customer_requested_at)) / 60000 > QUEUE_SLA_MINUTES;
  const title = state.reveal && label ? scenarioName(label) : `${w.external_reference} · ${w.customer_id}`;
  return `<div class="item ${w.id === state.selectedId ? "selected" : ""}" data-id="${esc(w.id)}">
    <div class="top-line"><span class="scenario">${esc(title)}</span><b>${usd(w.amount_cents)}</b></div>
    <div class="top-line small">
      <span class="badges">${pill(w.recommendation)}${w.sar_reasons?.length ? pill("sar", "SAR") : ""}${w.reviewer_id ? pill("status", w.reviewer_id) : ""}</span>
      <span class="badges">${overdue ? pill("overdue", "past SLA") : ""}${pill("age", `customer waiting ${waited(w.customer_requested_at)}`)}</span>
    </div>
  </div>`;
}

// A reviewer sees the full investigation only once it's theirs, so other cases are shown
// read-only through the ops-admin view, and the page says so.
async function loadInvestigation(id) {
  const asOps = await call(USERS.ops, "GET", `/ops/withdrawals/${id}`);
  if (asOps.body?.reviewer_id !== USERS.reviewer) return { investigation: asOps.body, viewer: USERS.ops };
  const asReviewer = await call(USERS.reviewer, "GET", `/reviewer/withdrawals/${id}`);
  return { investigation: asReviewer.body, viewer: USERS.reviewer };
}

async function renderDetail(id) {
  const detail = document.getElementById("detail");
  if (!detail) return;
  const { investigation: w, viewer } = await loadInvestigation(id);
  if (!w || !w.recommendation) {
    detail.innerHTML = `<div class="card empty">Could not load ${esc(id)}.</div>`;
    return;
  }
  const label = state.labels.get(w.external_reference);
  const rec = w.recommendation;
  const failing = rec.checks.filter((c) => c.outcome !== "pass");
  const passing = rec.checks.filter((c) => c.outcome === "pass");
  const blocking = failing.flatMap((c) => c.reasons).filter((r) => !r.overridable);
  const { cause, rest } = rootCause(failing);
  detail.innerHTML = `
    <div class="card">
      <div class="inv-head">
        <div>
          <div class="muted small">${esc(w.external_reference)} · ${esc(w.customer.full_name)} (${esc(w.customer_id)}) · to ${esc(w.payout_method_id)}</div>
          <div class="amount">${usd(w.amount_cents)}</div>
          <div class="facts">
            <span><b>Status</b>${pill("status", w.status)}</span>
            <span><b>Customer waiting</b>${esc(waited(w.customer_requested_at))}</span>
            <span><b>Asked</b>${esc(when(w.customer_requested_at))}</span>
            <span><b>Rules version</b>${esc(rec.policy_version)}</span>
            ${state.reveal && label ? `<span><b>Planted</b>${esc(scenarioName(label))} → right answer ${pill(label.expected)}</span>` : ""}
          </div>
        </div>
        <div style="text-align:right">
          <div class="muted small">Recommendation</div>
          ${pill(rec.outcome, rec.outcome.toUpperCase(), "big-badge")}
          <div class="small" style="margin-top:.4rem">${blocking.length ? pill("hard", "Approval blocked") : pill("ok", "Can be approved")}</div>
        </div>
      </div>
    </div>
    ${accessBanner(w, viewer)}
    ${rec.sar_reasons.length ? `<div class="banner sar"><b>Flagged for Compliance: possible Suspicious Activity Report.</b>
      ${esc(rec.sar_reasons.map(reasonLabel).join("; "))}. The service flags it; a person decides whether to file.</div>` : ""}
    <div class="detail-grid">
      <div class="stack">
        ${actionPanel(w, blocking)}
        ${failing.length ? "" : `<div class="banner success"><b>Every check passed.</b> The service recommends approval, but nothing pays until a person approves it.</div>`}
        ${cause ? rootCauseCard(cause) : ""}
        ${rest.length ? `<div class="checks">${rest.map(checkCard).join("")}</div>` : ""}
        ${rec.narrative ? `<details class="banner narrative"><summary><b>AI summary</b> (advisory only: written after the decision above, never read back)</summary><pre>${esc(rec.narrative)}</pre></details>` : ""}
        <details class="passed-line"><summary>✓ ${passing.length} of ${rec.checks.length} checks passed: ${esc(passing.map((c) => CHECK_TITLES[c.check] ?? c.check).join(", "))}</summary>
          <div class="checks" style="margin-top:.6rem">${passing.map(checkCard).join("")}</div></details>
        <div id="audit-card"></div>
        ${w.decision ? `<div class="card"><h3>Decision (final, can't be edited)</h3>${json(w.decision)}</div>` : ""}
      </div>
      ${customerPanel(w.customer)}
    </div>`;
  wireActions(w);
  wireCustomerLinks(w.customer_id);
  renderAuditCard(w.id);
}

// rootCause pulls out a fact that explains other reasons, so it is said once rather than three times.
function rootCause(failing) {
  const all = failing.flatMap((c) => c.reasons.map((r) => ({ ...r, check: c })));
  for (const rule of ROOT_CAUSES) {
    const root = all.find((r) => r.code === rule.root);
    if (!root) continue;
    const owner = root.check.evidence.owner_customer_id;
    const explained = all.filter((r) => rule.explains.includes(r.code));
    const covered = new Set([rule.root, ...rule.explains]);
    const rest = failing
      .map((c) => ({ ...c, reasons: c.reasons.filter((r) => !covered.has(r.code)) }))
      .filter((c) => c.reasons.length > 0);
    return { cause: { rule, root, owner, explained }, rest };
  }
  return { cause: null, rest: failing };
}

function rootCauseCard({ rule, root, owner, explained }) {
  return `<div class="root-cause">
    <div class="check-head"><h3>${esc(rule.title)}</h3>${pill(root.overridable ? "soft" : "hard", root.overridable ? "Reviewer can override" : "Blocks approval")}</div>
    <p style="margin-top:.4rem">${esc(root.message)} ${owner ? `<button class="chip" data-customer="${esc(owner)}">Open ${esc(owner)}</button>` : ""}</p>
    ${explained.length ? `<div class="supporting muted">The same fact also explains:<ul>${explained.map((r) => `<li>${esc(r.message)}</li>`).join("")}</ul></div>` : ""}
  </div>`;
}

function checkCard(check) {
  const reasons = check.reasons.map((r) => `<li>${r.overridable ? pill("soft", "Reviewer can override") : pill("hard", "Blocks approval")}
    <div>${esc(r.message)}</div></li>`).join("");
  const verdict = { pass: "OK", hold: "Hold", reject: "Reject" }[check.outcome] ?? check.outcome;
  // Failing checks show their facts inline; passing ones keep them one click away.
  const facts = check.outcome === "pass"
    ? `<details><summary class="muted">Evidence</summary>${factsTable(check.evidence)}</details>`
    : factsTable(check.evidence);
  return `<div class="check ${esc(check.outcome)}">
    <div class="check-head"><h3>${esc(CHECK_TITLES[check.check] ?? check.check)}</h3>${pill(check.outcome, verdict)}</div>
    ${reasons ? `<ul>${reasons}</ul>` : ""}
    ${facts}
  </div>`;
}

// factsTable shows a check's evidence as plain rows; customer IDs become buttons that open them.
function factsTable(evidence) {
  const rows = Object.entries(evidence ?? {}).map(([key, value]) => {
    let shown;
    if (key === "linked_customers" && Array.isArray(value)) {
      shown = value.map((id) => `<button class="chip" data-customer="${esc(id)}">${esc(id)}</button>`).join(" ") || "none";
    } else if (key === "owner_customer_id") {
      shown = `<button class="chip" data-customer="${esc(value)}">${esc(value)}</button>`;
    } else if (key.endsWith("_cents") && typeof value === "number") {
      shown = esc(usd(value));
    } else if (Array.isArray(value)) {
      shown = value.length ? esc(value.map((v) => (typeof v === "object" ? Object.values(v).join(" · ") : v)).join("; ")) : "none";
    } else if (value === null || value === undefined) {
      shown = "—";
    } else {
      shown = esc(typeof value === "object" ? JSON.stringify(value) : value);
    }
    return `<tr><td>${esc(key.replaceAll("_", " "))}</td><td>${shown}</td></tr>`;
  }).join("");
  return rows ? `<table class="facts-table">${rows}</table>` : "";
}

function wireCustomerLinks(currentCustomerId) {
  main().querySelectorAll("[data-customer]").forEach((button) =>
    button.addEventListener("click", () => openCustomerComparison(currentCustomerId, button.dataset.customer)));
}

// Side by side: the customer asking for money, and the linked customer, as a reviewer sees them.
async function openCustomerComparison(currentId, linkedId) {
  const [current, linked] = await Promise.all([
    call(USERS.reviewer, "GET", `/customers/${encodeURIComponent(currentId)}`),
    call(USERS.reviewer, "GET", `/customers/${encodeURIComponent(linkedId)}`),
  ]);
  const column = (title, profile) => `<div class="stack">
    <h3>${esc(title)}: ${esc(profile.id)}</h3>
    ${customerPanel(profile.context)}
    <div class="card"><h3>Their withdrawals through this service</h3>
      ${profile.withdrawals.length ? `<table>${profile.withdrawals.map((x) => `<tr><td>${esc(x.external_reference)}</td><td>${usd(x.amount_cents)}</td><td>${pill(x.recommendation)}</td><td>${pill("status", x.status)}</td></tr>`).join("")}</table>` : '<p class="muted small">None.</p>'}
    </div></div>`;
  const backdrop = document.createElement("div");
  backdrop.className = "modal-backdrop";
  backdrop.innerHTML = `<div class="modal" role="dialog" aria-label="Compare customers">
    <div class="modal-head"><h2>Compare customers</h2><button class="btn" data-close>Close</button></div>
    <div class="grid-2">${column("Asking for this payout", current.body)}${column("Linked", linked.body)}</div>
  </div>`;
  backdrop.addEventListener("click", (event) => {
    if (event.target === backdrop || event.target.hasAttribute("data-close")) backdrop.remove();
  });
  document.body.append(backdrop);
}

// The append-only record and the provider's view, on the case itself.
async function renderAuditCard(id) {
  const [trail, tracking] = await Promise.all([
    call(USERS.compliance, "GET", `/compliance/withdrawals/${id}/audit`).then((r) => r.body),
    call(USERS.support, "GET", `/support/withdrawals/${id}`).then((r) => r.body),
  ]);
  const card = document.getElementById("audit-card");
  if (!card || !trail || !tracking) return;
  const provider = trail.provider_events.at(-1);
  card.innerHTML = `<div class="card">
    <div class="section-title"><h3>Audit trail and payment status</h3>
      <span class="muted small">Append-only: the database refuses edits and deletes. Read as ${esc(USERS.compliance)}.</span></div>
    <div class="grid-2">
      <ul class="mini-timeline">${trail.events.map((e) => `<li><span><b>${esc(e.action.replaceAll("_", " "))}</b> · ${esc(e.actor_id)}</span><span class="muted">${esc(when(e.occurred_at))}</span></li>`).join("")}</ul>
      <div class="stack">
        <div><b>Payment provider:</b> ${provider ? `${esc(provider.reported_status)} (${esc(provider.outcome.replaceAll("_", " "))})` : '<span class="muted">nothing reported yet</span>'}</div>
        ${tracking.payment_issues.length ? tracking.payment_issues.map((m) => `<div class="banner error">${esc(m)}</div>`).join("") : '<div class="muted small">No mismatch between our status and the provider\'s.</div>'}
        <a href="#audit" class="small">Full audit trail, and play the provider →</a>
      </div>
    </div></div>`;
}

function accessBanner(w, viewer) {
  if (viewer === USERS.reviewer) {
    return `<div class="banner success access"><span>You're <b>${esc(USERS.reviewer)}</b> and this case is yours: the actions below are live.</span></div>`;
  }
  if (w.reviewer_id) {
    return `<div class="banner info access"><span><b>Claimed by ${esc(w.reviewer_id)}.</b> Only they can decide it, so you're seeing a read-only copy
      (as ${esc(USERS.ops)}). An ops admin can reassign it; nobody else can act on it.</span></div>`;
  }
  return `<div class="banner info access"><span><b>Read-only preview.</b> Reviewers only see a case's full details once they claim it,
    so this copy comes from the ops-admin view. Press <b>Claim</b> to take it as ${esc(USERS.reviewer)} and unlock the actions.</span></div>`;
}

function customerPanel(c) {
  const deposits = c.recent_deposits.map((d) => `<tr><td>${esc(day(d.created_at))}</td><td>${usd(d.amount_cents)}</td><td>${pill(d.status === "settled" ? "ok" : "hold", d.status)}</td></tr>`).join("");
  const withdrawals = c.recent_withdrawals.map((x) => `<tr><td>${esc(day(x.requested_at))}</td><td>${usd(x.amount_cents)}</td><td>${pill("status", x.status)}</td></tr>`).join("");
  return `<div class="card context">
    <h3>Customer</h3>
    <dl>
      <dt>Name</dt><dd>${esc(c.full_name)}</dd>
      <dt>Balance</dt><dd>${usd(c.balance_cents)}</dd>
      <dt>Customer since</dt><dd>${esc(day(c.customer_since))}</dd>
      <dt>Identity (KYC)</dt><dd>${pill(c.kyc_status === "verified" ? "ok" : "hold", c.kyc_status)}</dd>
      <dt>Account</dt><dd>${pill(c.account_status === "active" ? "ok" : "hold", c.account_status)}</dd>
    </dl>
    <h3 class="small">Recent deposits</h3>
    ${deposits ? `<table>${deposits}</table>` : '<p class="muted small">None.</p>'}
    <h3 class="small" style="margin-top:.6rem">Recent withdrawals</h3>
    ${withdrawals ? `<table>${withdrawals}</table>` : '<p class="muted small">None.</p>'}
  </div>`;
}

function actionPanel(w, blocking) {
  const mine = w.reviewer_id === USERS.reviewer;
  const claimed = mine && w.status === "claimed";
  const result = state.lastResult;
  const resultBanner = !result ? "" : result.ok
    ? `<div class="banner success"><b>${esc(result.title)}</b> ${esc(result.detail ?? "")}</div>`
    : `<div class="banner error"><b>${esc(result.title)}</b><ul>${result.problems.map((p) => `<li>${esc(p.message)}</li>`).join("")}</ul></div>`;
  return `<div class="card actions">
    <div class="section-title"><h3>Reviewer actions, as ${esc(USERS.reviewer)}</h3>
      <span class="muted small">Approving re-runs every check first.</span></div>
    <div class="buttons">
      <button class="btn" data-action="claim" ${w.status === "queued" ? "" : "disabled"}>Claim</button>
      <button class="btn" data-action="hold" ${claimed ? "" : "disabled"}>Hold</button>
      <button class="btn" data-action="release" ${mine && w.status === "on_hold" ? "" : "disabled"}>Release</button>
      <button class="btn" data-action="reinvestigate" ${claimed ? "" : "disabled"}>Re-run checks</button>
      <button class="btn primary" data-action="approve" ${claimed ? "" : "disabled"}>Approve${blocking.length ? " (try it)" : ""}</button>
      <button class="btn danger" data-action="reject" ${claimed ? "" : "disabled"}>Reject</button>
    </div>
    <textarea id="note" rows="2" placeholder="Note: needed to hold, to reject, or to go against the recommendation"></textarea>
    ${resultBanner}
  </div>`;
}

function wireActions(w) {
  main().querySelectorAll("[data-action]").forEach((button) =>
    button.addEventListener("click", () => act(button.dataset.action, w)));
}

const ACTION_DONE = {
  claim: "Claimed. The case is yours; the actions are unlocked.",
  hold: "On hold. It stays yours until you release it.",
  release: "Released. Every check ran again on today's data.",
  reinvestigate: "Checks re-run on today's data.",
  approve: "Approved. Nothing is paid until the payment provider confirms it.",
  reject: "Rejected. The decision is final and recorded with your note.",
};

async function act(action, w) {
  const note = document.getElementById("note").value.trim();
  const base = `/reviewer/withdrawals/${w.id}`;
  const requests = {
    claim: () => call(USERS.reviewer, "POST", `${base}/claim`),
    hold: () => call(USERS.reviewer, "POST", `${base}/hold`, { note }),
    release: () => call(USERS.reviewer, "POST", `${base}/release`),
    reinvestigate: () => call(USERS.reviewer, "POST", `${base}/reinvestigate`),
    approve: () => call(USERS.reviewer, "POST", `${base}/decision`, { outcome: "approve", recommendation_id: w.recommendation.id, note: note || null }),
    reject: () => call(USERS.reviewer, "POST", `${base}/decision`, { outcome: "reject", recommendation_id: w.recommendation.id, note: note || null }),
  };
  const response = await requests[action]();
  state.lastResult = response.status === 200
    ? { ok: true, title: ACTION_DONE[action] }
    : { ok: false, title: `The service refused to ${action} (HTTP ${response.status}):`, problems: response.body?.errors ?? [] };
  await renderDetail(w.id);
  state.lastList = await loadList();
  paintList(state.lastList);
}

// ---------- Who sees what ----------

async function renderAudiences() {
  if (!state.selectedId) return needSelection("Who sees what");
  const id = state.selectedId;
  const full = await call(USERS.ops, "GET", `/ops/withdrawals/${id}`);
  const customerUser = `user-${full.body.customer_id}`;
  const others = (await call(USERS.ops, "GET", "/ops/withdrawals?limit=20")).body;
  const otherCustomer = `user-${others.find((x) => x.customer_id !== full.body.customer_id)?.customer_id ?? "unknown"}`;
  const [support, customer] = await Promise.all([
    call(USERS.support, "GET", `/support/withdrawals/${id}`),
    call(customerUser, "GET", `/customer/withdrawals/${id}`),
  ]);
  const refusals = await Promise.all([
    call(USERS.support, "GET", `/ops/withdrawals/${id}`).then((r) => ["Support asks for the full investigation", USERS.support, r]),
    call(otherCustomer, "GET", `/customer/withdrawals/${id}`).then((r) => ["A different customer asks for this withdrawal", otherCustomer, r]),
    call(USERS.ops, "POST", `/reviewer/withdrawals/${id}/decision`, { outcome: "approve", recommendation_id: full.body.recommendation.id }).then((r) => ["An ops admin tries to approve it", USERS.ops, r]),
    call(USERS.compliance, "POST", `/ops/withdrawals/${id}/assign`, { reviewer_id: USERS.reviewer }).then((r) => ["Compliance tries to reassign it", USERS.compliance, r]),
  ]);
  const internal = ["recommendation", "checks", "reasons", "evidence", "narrative", "note", "decision", "customer"];
  const fields = (body) => Object.keys(body ?? {}).map((k) => `<code class="${internal.includes(k) ? "secret" : ""}">${esc(k)}</code>`).join("");
  const outcomeText = (r) => r.status === 403 ? "Refused: not allowed for this role" : r.status === 404 ? "Refused: as if it doesn't exist" : `HTTP ${r.status}`;
  main().innerHTML = `
    <div class="stack">
      <div><h2>One withdrawal, three audiences</h2>
        <p class="lede">The same withdrawal through each role's own endpoint. Support and the customer get responses that
        have nowhere to put reasons, notes or evidence, so nothing can leak by accident. Fields in red are internal.</p></div>
      <div class="grid-3">
        <div class="card pane"><h3>Reviewer or ops admin</h3><div class="fieldlist">${fields(full.body)}</div>
          <p class="small muted">Every check, every reason, the evidence, and the customer's history.</p>${json(full.body)}</div>
        <div class="card pane"><h3>Support: "where's my withdrawal?"</h3><div class="fieldlist">${fields(support.body)}</div>
          <p class="small muted">Every step and when, but never why.</p>${json(support.body)}</div>
        <div class="card pane"><h3>The customer</h3><div class="fieldlist">${fields(customer.body)}</div>
          <p class="small muted">A hold reads as "in review".</p>${json(customer.body)}</div>
      </div>
      <div class="card"><h3>And what each role can't do</h3>
        <table><tr><th>Attempt</th><th>As</th><th>Result</th></tr>
        ${refusals.map(([what, who, r]) => `<tr><td>${esc(what)}</td><td><code>${esc(who)}</code></td><td>${pill(`http${String(r.status)[0]}`, r.status)} ${esc(outcomeText(r))}</td></tr>`).join("")}
        </table></div>
    </div>`;
}

// ---------- Audit trail and provider ----------

async function renderAudit() {
  if (!state.selectedId) return needSelection("Audit & provider");
  const id = state.selectedId;
  const trail = (await call(USERS.compliance, "GET", `/compliance/withdrawals/${id}/audit`)).body;
  const w = trail.withdrawal;
  const providerReady = ["approved", "submitted", "paid", "failed"].includes(w.status);
  main().innerHTML = `
    <div class="stack">
      <div><h2>${esc(w.external_reference)} · ${usd(w.amount_cents)} · ${pill("status", w.status)}</h2>
        <p class="lede">The record Compliance reads: who did what, and when. The database itself refuses to edit,
        delete or wipe these entries.</p></div>
      <div class="grid-2">
        <div class="card"><h3>Timeline, as ${esc(USERS.compliance)} (read-only)</h3>
          <ol class="timeline" style="margin-top:.8rem">
          ${trail.events.map((e) => `<li><b>${esc(e.action.replaceAll("_", " "))}</b> by <code>${esc(e.actor_id)}</code> ${pill("status", e.actor_role)}
            <div class="when">${esc(when(e.occurred_at))} · trace ${esc(e.trace_id.slice(0, 8))}</div>
            <details><summary class="small muted">details</summary>${json(e.details)}</details></li>`).join("")}
          </ol>
          <p class="small muted">${trail.recommendations.length} investigation(s) on record. Re-running the checks adds a new one; it never overwrites.</p>
        </div>
        <div class="stack">
          <div class="card actions"><h3>Play the payment provider</h3>
            <p class="small muted">Each button signs a callback with the shared secret and sends it through the real
            callback endpoint. "Paid" is recorded only here, never at approval.</p>
            ${providerReady ? "" : `<div class="banner info">This withdrawal is ${esc(w.status)}, not approved. A "paid" callback now will be refused and shown to ops. Try it, or approve one on the review desk first.</div>`}
            <div class="buttons">
              <button class="btn" data-status="received">Provider: received</button>
              <button class="btn primary" data-status="paid">Provider: paid</button>
              <button class="btn danger" data-status="failed">Provider: failed</button>
              <button class="btn" data-status="settled_maybe">Unrecognized status</button>
              <button class="btn" data-resend ${state.lastEventId ? "" : "disabled"}>Send the last event again</button>
            </div>
            <div id="provider-result"></div>
          </div>
          <div class="card actions"><h3>Play the processor</h3>
            <p class="small muted">Pick a processor: each event is written in that processor's own format, signed with its
            own scheme, and sent through <code>/processors/{adapter}/events</code>. Deposit events are about this customer's
            latest deposit (${esc(latestDeposit(w) ?? "none on file")}). The Aeropay- and PayNearMe-shaped adapters are
            examples built from public documentation, not partnerships.</p>
            <label class="small">Processor
              <select id="processor-pick">
                ${["simulator", "generic", "aeropay_example", "paynearme_example"].map((a) => `<option value="${a}" ${state.processor === a ? "selected" : ""}>${a.replaceAll("_", " ")}</option>`).join("")}
              </select></label>
            <div class="buttons">
              <button class="btn danger" data-processor="deposit:deposit_charged_back">Chargeback</button>
              <button class="btn" data-processor="deposit:deposit_charged_back:partial">Partial chargeback</button>
              <button class="btn" data-processor="deposit:chargeback_reversed">Chargeback reversed</button>
              <button class="btn" data-processor="deposit:deposit_returned">ACH decline / return</button>
              <button class="btn" data-processor="deposit:unknown">Unknown status word</button>
              <button class="btn" data-processor="payout:payout_received">Payout received</button>
              <button class="btn primary" data-processor="payout:payout_paid">Payout paid</button>
            </div>
            <div id="processor-result"></div>
          </div>
          <div class="card"><h3>Provider events on record</h3>
            ${trail.provider_events.length ? `<table><tr><th>Event</th><th>Reported</th><th>What we did</th></tr>${trail.provider_events.map((e) => `<tr><td><code>${esc(e.event_id)}</code></td><td>${esc(e.reported_status)}</td><td>${pill(e.outcome.startsWith("refused") ? "reject" : "ok", e.outcome.replaceAll("_", " "))}</td></tr>`).join("")}</table>` : '<p class="muted small">None yet.</p>'}
          </div>
        </div>
      </div>
    </div>`;
  main().querySelectorAll("[data-status]").forEach((button) => button.addEventListener("click", async () => {
    const result = await simulateProvider(id, button.dataset.status);
    state.lastEventId = result.sent.event_id;
    await renderAudit();
    showProviderResult(result);
  }));
  main().querySelector("#processor-pick").addEventListener("change", (event) => { state.processor = event.target.value; });
  main().querySelectorAll("[data-processor]").forEach((button) => button.addEventListener("click", async () => {
    const [kind, meaning, partial] = button.dataset.processor.split(":");
    const deposit = latestDepositRecord(w);
    if (kind === "deposit" && !deposit) return;
    const adapter = state.processor ?? "simulator";
    const body = kind === "payout"
      ? { adapter, kind, meaning, reference: id, item_id: `po-${id.slice(0, 8)}`, transaction_id: `po-${id.slice(0, 8)}` }
      : { adapter, kind, meaning, reference: deposit.id, item_id: `dispute-${deposit.id}`,
          amount_cents: partial ? Math.round(deposit.amount_cents / 4) : deposit.amount_cents };
    const result = await simulateProcessor(body);
    await renderAudit();
    showProcessorResult(result);
  }));
  main().querySelector("[data-resend]").addEventListener("click", async () => {
    const result = await simulateProvider(id, "paid", state.lastEventId);
    await renderAudit();
    showProviderResult(result);
  });
}

function latestDepositRecord(w) {
  const deposits = w.customer?.recent_deposits ?? [];
  return deposits[0] ?? null;
}
function latestDeposit(w) { return latestDepositRecord(w)?.id ?? null; }

async function simulateProcessor(body) {
  const response = await fetch("/demo/processor-events", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
  });
  const text = await response.text();
  let result;
  try { result = JSON.parse(text); } catch { result = { status: response.status, response: { errors: [{ message: text.trim() }] } }; }
  logCall({ user: `${body.adapter} (signed by its own scheme)`, method: "POST", path: `/processors/${body.adapter}/events`, body: result.sent, status: result.status, response: result.response, ms: 0 });
  return result;
}

function showProcessorResult(result) {
  const r = result.response ?? {};
  const explain = {
    applied: "Applied: the processor's state moved, and any case it opens is in the queue.",
    no_change: "No change: the processor already said that.",
    unknown_status: "Not understood: the word isn't in this processor's map. It's recorded, blocks this customer's payouts, and is grouped into one case for ops.",
    unmatched: "Matched nothing: a person gets a case to find the right deposit.",
    refused_out_of_order: "Refused: that isn't a possible move from the processor's last state. It's on the record.",
    refused_unknown_status: "Refused: an unknown payout word. Nothing moved; the word has its own case.",
  };
  const ack = r.results?.[0];
  const message = r.errors
    ? `<div class="banner error"><b>HTTP ${result.status}</b> ${esc(r.errors[0].message)}</div>`
    : `<div class="banner ${ack?.outcome?.startsWith("refused") || ack?.outcome === "unknown_status" ? "error" : "success"}"><b>${esc(explain[ack?.outcome] ?? ack?.outcome)}</b>
       ${ack?.duplicate ? " A repeat: the first answer was returned and nothing changed." : ""}
       ${ack?.withdrawals_rechecked ? ` ${ack.withdrawals_rechecked} open withdrawal(s) re-checked.` : ""}
       ${(ack?.cases ?? []).length ? `<div class="small">Cases: ${ack.cases.map((c) => `<a href="/app/cases/${esc(c.id)}">${esc(c.kind.replaceAll("_", " "))}</a>`).join(", ")}</div>` : ""}</div>`;
  document.getElementById("processor-result").innerHTML = message;
}

function showProviderResult(result) {
  const r = result.response ?? {};
  const explain = {
    applied: "Applied: the status moved.",
    no_change: "No change: we already had that status.",
    refused_unknown_status: "Refused: we don't recognize that status, so nothing changed. Ops can see it.",
    refused_illegal_transition: "Refused: that move isn't possible from the current status. Ops can see it.",
    refused_unknown_withdrawal: "Refused: no such withdrawal.",
  };
  const message = r.errors
    ? `<div class="banner error"><b>HTTP ${result.status}</b> ${esc(r.errors[0].message)}</div>`
    : `<div class="banner ${r.outcome?.startsWith("refused") ? "error" : "success"}"><b>${esc(explain[r.outcome] ?? r.outcome)}</b>${r.duplicate ? " This was a repeat of an earlier event: we returned the first answer and changed nothing." : ""}</div>`;
  document.getElementById("provider-result").innerHTML = message;
}

// ---------- Ops ----------

// The simulated operator admin: break it on purpose to see write-backs retried, fail
// into a case for ops, and reconcile find what changed behind our back.
const FAULT_WORDS = {
  healthy: "Healthy", timeout: "Times out", api_changed: "API changed (unknown answers)", lost_reply: "Applies, then the reply is lost",
};

async function adminSimCard() {
  const response = await fetch("/demo/admin-sim");
  if (!response.ok) return "";
  const sim = await response.json();
  const tone = { active: "ok", restricted: "hold", closed: "reject" };
  const rows = sim.accounts.map((a) => `<tr><td>${esc(a.customer_id)}</td><td>${pill(tone[a.status] ?? "hold", a.status)}</td>
    <td class="small">${esc((a.flags ?? []).join(", ")) || '<span class="muted">none</span>'}</td>
    <td>${a.status === "closed" ? '<span class="muted small">Closed: write-backs to it fail into a case</span>' : `<button class="btn small" type="button" data-sim-drift="${esc(a.customer_id)}" data-to="${a.status === "restricted" ? "active" : "restricted"}">${a.status === "restricted" ? "Lift" : "Restrict"} behind our back</button>
    <button class="btn small" type="button" data-sim-close="${esc(a.customer_id)}">Close</button>`}</td></tr>`).join("");
  return `<div class="card"><h3>Operator admin (simulated)</h3>
    <p class="muted small">Approved account actions are written here after the approval commits. Only this admin's confirmed answer marks one applied.</p>
    <label class="small">Admin behaviour
      <select id="sim-fault">${sim.faults.map((f) => `<option value="${esc(f)}" ${f === sim.fault ? "selected" : ""}>${esc(FAULT_WORDS[f] ?? f)}</option>`).join("")}</select></label>
    <button class="btn small" type="button" id="sim-reconcile">Run account reconcile now</button>
    <div id="sim-result" class="small muted" role="status"></div>
    ${rows ? `<table><tr><th>Customer</th><th>Status</th><th>Flags</th><th></th></tr>${rows}</table>` : '<p class="muted small">No account has been written to yet. Approve an account action in the app.</p>'}
  </div>`;
}

function wireAdminSim() {
  const result = (text) => { const el = document.getElementById("sim-result"); if (el) el.textContent = text; };
  const post = async (path, body) => {
    const response = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });
    const text = await response.text();
    logCall({ user: "demo", method: "POST", path, status: response.status, body, response: text });
    return { ok: response.ok, text };
  };
  document.getElementById("sim-fault")?.addEventListener("change", async (event) => {
    const r = await post("/demo/admin-sim/fault", { fault: event.target.value });
    result(r.ok ? `The admin now: ${FAULT_WORDS[event.target.value]}.` : r.text);
  });
  document.getElementById("sim-reconcile")?.addEventListener("click", async () => {
    const r = await post("/demo/admin-sim/reconcile");
    result(r.ok ? `Reconcile: ${r.text}` : r.text);
  });
  main().querySelectorAll("[data-sim-drift]").forEach((b) => b.addEventListener("click", async () => {
    await post(`/demo/admin-sim/accounts/${encodeURIComponent(b.dataset.simDrift)}/drift`, { status: b.dataset.to });
    renderOps();
  }));
  main().querySelectorAll("[data-sim-close]").forEach((b) => b.addEventListener("click", async () => {
    await post(`/demo/admin-sim/accounts/${encodeURIComponent(b.dataset.simClose)}/close`);
    renderOps();
  }));
}

// Play the operator's alerting systems and their Slack channel. Each alert is signed as the real
// sender would sign it and replayed through the same intake: dedup, bursts, unknown kinds, refusals.
const ALERT_KINDS = {
  self_exclusion: "Self-exclusion breach", prohibited_service: "Prohibited service", kyc_mismatch: "KYC mismatch",
  account_closure: "Account closure", geolocation: "Geolocation", failed_redemption: "Failed redemption",
  velocity: "Unusual velocity", chip_dumping: "Chip dumping (a kind we don't know)",
};

async function alertCards() {
  const [cases, slackResponse] = await Promise.all([call(USERS.ops, "GET", "/cases?limit=50"), fetch("/demo/slack")]);
  const customers = [...new Set((cases.body ?? []).map((c) => c.customer_id).filter(Boolean))].slice(0, 12);
  const slack = slackResponse.ok ? await slackResponse.json() : null;
  const options = customers.map((c) => `<option>${esc(c)}</option>`).join("") + '<option value="not-yet-ingested">not-yet-ingested (linked on arrival)</option>';
  const alerts = `<div class="card"><h3>Send an alert</h3>
    <p class="muted small">Signed and sent to <code>POST /alerts</code>, as a risk system would. An open alert holds the customer's withdrawals.</p>
    <div class="stack-sm">
      <label class="small">Kind <select id="alert-kind">${Object.entries(ALERT_KINDS).map(([k, v]) => `<option value="${k}">${esc(v)}</option>`).join("")}</select></label>
      <label class="small">Customer <select id="alert-customer">${options}</select></label>
      <label class="small">Title <input id="alert-title" value="Login from a blocked state" /></label>
      <div>
        <button class="btn small" type="button" data-alert-send="1">Send once</button>
        <button class="btn small" type="button" data-alert-send="100">Send a burst of 100</button>
        <button class="btn small" type="button" data-alert-send="unsigned">Send unsigned</button>
      </div>
      <div id="alert-result" class="small muted" role="status"></div>
    </div></div>`;
  const slackCard = !slack ? "" : `<div class="card"><h3>Slack channel (simulated)</h3>
    <p class="muted small">Messages in <code>#${esc(slack.channels[0].name)}</code> become alerts by the channel's patterns; anything else is an "unparsed alert". Outcomes are posted back to the thread. Nothing reaches a real Slack.</p>
    <div class="stack-sm">
      <label class="small">Message <input id="slack-text" value="[KYC mismatch] customer ${esc(customers[0] ?? "c1")}: passport name differs" /></label>
      <div>
        <button class="btn small" type="button" id="slack-post">Post</button>
        <button class="btn small" type="button" id="slack-edit" ${state.slackTs ? "" : "disabled"}>Edit the last one</button>
        <button class="btn small" type="button" id="slack-delete" ${state.slackTs ? "" : "disabled"}>Delete the last one</button>
        <label class="small"><input type="checkbox" id="slack-down" ${slack.down ? "checked" : ""}/> Slack is down</label>
      </div>
      <div id="slack-result" class="small muted" role="status"></div>
      ${slack.replies.length ? `<table><tr><th>Where</th><th>Posted</th></tr>${slack.replies.slice(-5).reverse().map((r) => `<tr><td>${r.thread_ts ? `<code>${esc(r.thread_ts)}</code>` : `#${esc(r.channel)}`}</td><td class="small">${esc(r.text)}</td></tr>`).join("")}</table>` : '<p class="muted small">Nothing posted yet. Close a Slack alert, or escalate a trade review, in the app; it posts within a few seconds.</p>'}
    </div></div>`;
  return `<div class="grid-2">${alerts}${slackCard}</div>`;
}

function wireAlerts() {
  const post = async (path, body) => {
    const response = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const text = await response.text();
    logCall({ user: "demo", method: "POST", path, status: response.status, body, response: text });
    try { return JSON.parse(text); } catch { return { status: response.status, error: text }; }
  };
  const say = (id, text) => { const el = document.getElementById(id); if (el) el.textContent = text; };
  const outcome = (a) => a ? `${a.outcome}: ${a.severity} ${a.recognised ? "" : "(unrecognised) "}case ${a.case_id.slice(0, 8)}, seen ${a.count}×, ${a.withdrawals_rechecked} withdrawal(s) re-checked` : "";
  main().querySelectorAll("[data-alert-send]").forEach((b) => b.addEventListener("click", async () => {
    const mode = b.dataset.alertSend;
    const r = await post("/demo/alerts", {
      source: "demo-risk", kind: document.getElementById("alert-kind").value, customer_id: document.getElementById("alert-customer").value,
      title: document.getElementById("alert-title").value, repeat: mode === "100" ? 100 : 1, unsigned: mode === "unsigned",
    });
    say("alert-result", r.status >= 400 ? `Refused (${r.status}), and counted on the intake page.` : outcome(r.response) + (r.copies > 1 ? `, after ${r.copies} copies` : ""));
  }));
  const slack = async (body) => {
    const r = await post("/demo/slack/messages", body);
    if (!body.edit_ts && !body.delete_ts) state.slackTs = r.ts;
    say("slack-result", r.response?.alert ? outcome(r.response.alert) : `${r.response?.outcome ?? r.status}${r.response?.why ? `: ${r.response.why}` : ""}`);
    ["slack-edit", "slack-delete"].forEach((id) => { const el = document.getElementById(id); if (el) el.disabled = !state.slackTs; });
  };
  document.getElementById("slack-post")?.addEventListener("click", () => slack({ text: document.getElementById("slack-text").value }));
  document.getElementById("slack-edit")?.addEventListener("click", () => slack({ text: document.getElementById("slack-text").value + " (edited)", edit_ts: state.slackTs }));
  document.getElementById("slack-delete")?.addEventListener("click", () => slack({ delete_ts: state.slackTs }));
  document.getElementById("slack-down")?.addEventListener("change", async (event) => {
    await post("/demo/slack/down", { down: event.target.checked });
    say("slack-result", event.target.checked ? "Slack is down: replies wait and retry with backoff; the intake page shows the lag." : "Slack is back: waiting replies post on the next retry.");
  });
}

// Documents (step 8): play the customer at the simulated KYC vendor, and take the vendor or the
// helpdesk down. Documents never come into our system; the vendor keeps them.
const DOC_KINDS = { photo_id: "Photo ID", selfie: "Selfie", proof_of_address: "Proof of address", bank_statement: "Bank statement" };
async function documentCards() {
  const [queue, kycResponse] = await Promise.all([call(USERS.ops, "GET", "/document-requests"), fetch("/demo/kyc")]);
  if (!kycResponse.ok) return "";
  const kyc = await kycResponse.json();
  const waiting = (queue.body?.items ?? []).filter((r) => r.status === "requested" && r.vendor.request_id);
  const options = waiting.map((r) => `<option value="${esc(r.vendor.request_id)}" data-kinds="${esc(r.documents.join(","))}">${esc(r.customer_id)}: ${esc(r.documents.map((k) => DOC_KINDS[k] ?? k).join(", "))}</option>`).join("");
  const upload = `<div class="card"><h3>The customer uploads (simulated KYC vendor)</h3>
    <p class="muted small">Request documents from a case in the app, then play the customer here. The vendor checks the document and keeps it; we get its reference and result. A deadline can be passed now to see expiry.</p>
    ${waiting.length ? `<div class="stack-sm">
      <label class="small">Request <select id="kyc-request">${options}</select></label>
      <label class="small">Document <select id="kyc-kind">${Object.entries(DOC_KINDS).map(([k, v]) => `<option value="${k}">${esc(v)}</option>`).join("")}</select></label>
      <div>
        <button class="btn small" type="button" data-kyc-upload="passed">Upload: vendor passes it</button>
        <button class="btn small" type="button" data-kyc-upload="failed">Upload: vendor fails it</button>
        <button class="btn small" type="button" data-kyc-upload="wrong_document">Upload the wrong document</button>
        <button class="btn small" type="button" id="kyc-expire">Pass the deadline now</button>
      </div>
    </div>` : '<p class="muted small">No request is waiting on a customer. Open a case in the app and press Request documents.</p>'}
    <div class="stack-sm">
      <p class="small">Sent by email instead? Upload it as staff, then attach the reference in the app:</p>
      <div><input id="kyc-email-customer" placeholder="customer ID" /> <button class="btn small" type="button" id="kyc-email">Upload as staff</button></div>
      <div id="kyc-result" class="small muted" role="status"></div>
    </div></div>`;
  const outside = `<div class="card"><h3>Vendor and helpdesk (simulated)</h3>
    <div class="stack-sm">
      <label class="small"><input type="checkbox" id="kyc-down" ${kyc.vendor_down ? "checked" : ""}/> KYC vendor is down</label>
      <label class="small"><input type="checkbox" id="helpdesk-down" ${kyc.helpdesk_down ? "checked" : ""}/> Helpdesk is down</label>
      <div id="outside-result" class="small muted" role="status"></div>
      ${kyc.tickets.length ? `<table><tr><th>Ticket</th><th>Customer</th><th>Subject</th></tr>${kyc.tickets.slice(-5).reverse().map((t) => `<tr><td><code>${esc(t.ticket_id)}</code></td><td>${esc(t.customer_id)}</td><td class="small">${esc(t.subject)}</td></tr>`).join("")}</table>` : '<p class="muted small">No messages sent yet. Each one needs a person to press send in the app.</p>'}
    </div></div>`;
  return `<div class="grid-2">${upload}${outside}</div>`;
}

function wireDocuments() {
  const post = async (path, body) => {
    const response = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body ?? {}) });
    const text = await response.text();
    logCall({ user: "demo", method: "POST", path, status: response.status, body, response: text });
    try { return { status: response.status, ...JSON.parse(text) }; } catch { return { status: response.status, error: text }; }
  };
  const say = (id, text) => { const el = document.getElementById(id); if (el) el.textContent = text; };
  // Offer only the documents the chosen request asked for.
  const requestSelect = document.getElementById("kyc-request");
  const syncKinds = () => {
    const kinds = (requestSelect?.selectedOptions[0]?.dataset.kinds ?? "").split(",").filter(Boolean);
    const kindSelect = document.getElementById("kyc-kind");
    if (kindSelect && kinds.length) kindSelect.innerHTML = kinds.map((k) => `<option value="${esc(k)}">${esc(DOC_KINDS[k] ?? k)}</option>`).join("");
  };
  requestSelect?.addEventListener("change", syncKinds);
  syncKinds();
  main().querySelectorAll("[data-kyc-upload]").forEach((b) => b.addEventListener("click", async () => {
    const r = await post("/demo/kyc/upload", { vendor_request_id: document.getElementById("kyc-request").value, kind: document.getElementById("kyc-kind").value, result: b.dataset.kycUpload });
    say("kyc-result", r.status >= 400 ? `Refused: ${r.error}` : `Uploaded ${r.document_ref}. The app collects it within a few seconds.`);
  }));
  document.getElementById("kyc-expire")?.addEventListener("click", async () => {
    const option = document.getElementById("kyc-request").selectedOptions[0];
    const queue = await call(USERS.ops, "GET", "/document-requests");
    const request = (queue.body?.items ?? []).find((r) => r.vendor.request_id === option.value);
    if (!request) return say("kyc-result", "That request isn't waiting any more.");
    const r = await post(`/demo/kyc/requests/${request.id}/deadline-passed`);
    say("kyc-result", r.status >= 400 ? `Refused: ${r.error}` : "Deadline passed: it expires on the next pass, and ops gets a task.");
  });
  document.getElementById("kyc-email")?.addEventListener("click", async () => {
    const r = await post("/demo/kyc/upload", { customer_id: document.getElementById("kyc-email-customer").value.trim(), kind: document.getElementById("kyc-kind")?.value ?? "photo_id" });
    say("kyc-result", r.status >= 400 ? `Refused: ${r.error}` : `Vendor reference ${r.document_ref}: attach it on the request in the app, with a note.`);
  });
  document.getElementById("kyc-down")?.addEventListener("change", async (event) => {
    await post("/demo/kyc/down", { vendor: event.target.checked });
    say("outside-result", event.target.checked ? "Vendor down: requests show “waiting on vendor”, reminders pause, nothing expires." : "Vendor back: requests reach it on the next retry; deadlines move by the outage.");
  });
  document.getElementById("helpdesk-down")?.addEventListener("change", async (event) => {
    await post("/demo/kyc/down", { helpdesk: event.target.checked });
    say("outside-result", event.target.checked ? "Helpdesk down: Send fails and the draft stays, ready to send again." : "Helpdesk back.");
  });
}

// Trades (step 9): plant a trading pattern through the real ingest API, as the trading platform
// would send it, then work the review in the app.
function tradeCard() {
  return `<div class="card"><h3>Play the trading platform</h3>
    <p class="muted small">Each button sends markets, a promo and trades to <code>POST /ingest/trades</code> for customers with no open trade review. The checks run on ingest; a review opens and holds the customer's withdrawals.</p>
    <div class="stack-sm">
      <div>
        <button class="btn small" type="button" data-trades="promo_churn">A promo released without its turnover</button>
        <button class="btn small" type="button" data-trades="linked_ring">5 linked accounts trading against each other</button>
        <button class="btn small" type="button" data-trades="big_stake">A stake far above the customer's usual</button>
      </div>
      <div><button class="btn small" type="button" id="trades-void" ${state.tradeMarket ? "" : "disabled"}>Void the last scenario's market</button></div>
      <div id="trades-result" class="small muted" role="status"></div>
    </div></div>`;
}

function wireTrades() {
  const say = (html) => { const el = document.getElementById("trades-result"); if (el) el.innerHTML = html; };
  const post = async (body) => {
    const response = await fetch("/demo/trades", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const text = await response.text();
    logCall({ user: "demo", method: "POST", path: "/demo/trades", status: response.status, body, response: text });
    try { return { status: response.status, ...JSON.parse(text) }; } catch { return { status: response.status, error: text }; }
  };
  const links = (checked) => (checked?.opened ?? []).map((id) => `<a href="/app/trade-reviews/${esc(id)}" target="_blank" rel="noopener">${esc(id.slice(0, 8))}</a>`).join(", ");
  main().querySelectorAll("[data-trades]").forEach((b) => b.addEventListener("click", async () => {
    const r = await post({ scenario: b.dataset.trades });
    if (r.status >= 400) return say(`Refused: ${esc(r.error ?? JSON.stringify(r.response))}`);
    state.tradeMarket = r.market_id;
    const voidButton = document.getElementById("trades-void");
    if (voidButton) voidButton.disabled = false;
    const opened = links(r.response?.trade_reviews);
    say(`${r.trades} trades for ${esc(r.customers.join(", "))} on ${esc(r.market_id)}. ${opened ? `Review(s) opened: ${opened}` : "No review opened."}`);
  }));
  document.getElementById("trades-void")?.addEventListener("click", async () => {
    const r = await post({ scenario: "void_market", market_id: state.tradeMarket });
    const answer = r.response ?? {};
    say(r.status >= 400 ? `Refused: ${esc(JSON.stringify(answer))}` : `Market ${esc(state.tradeMarket)} voided: its trades no longer count; ${answer.rechecks ?? 0} customer(s) re-checked. ${links(answer.trade_reviews)}`);
  });
}

async function renderOps() {
  const [workload, reconciliation, sars, decisions, adminSim, alerts, documents] = await Promise.all([
    call(USERS.ops, "GET", "/ops/workload"),
    call(USERS.ops, "GET", "/ops/reconciliation"),
    call(USERS.compliance, "GET", "/compliance/sar-candidates?limit=100"),
    call(USERS.compliance, "GET", "/compliance/decisions?limit=20"),
    adminSimCard(),
    alertCards(),
    documentCards(),
  ]);
  const wl = workload.body;
  const rc = reconciliation.body;
  main().innerHTML = `
    <div class="stack">
      <div class="kpis">
        <div class="kpi"><div class="value">${wl.unclaimed}</div><div class="label">Waiting to be claimed</div></div>
        <div class="kpi"><div class="value">${wl.overdue_unclaimed}</div><div class="label">Waiting longer than the 2-hour target</div></div>
        <div class="kpi"><div class="value">${rc.open_findings.length}</div><div class="label">Approved payouts the provider has gone quiet on</div></div>
        <div class="kpi"><div class="value">${rc.refused_provider_events.length}</div><div class="label">Provider messages refused and flagged</div></div>
        <div class="kpi"><div class="value">${sars.body.length}</div><div class="label">Cases flagged for a possible SAR</div></div>
      </div>
      <div class="grid-2">
        <div class="card"><h3>Workload by reviewer</h3>
          ${wl.reviewers.length ? `<table><tr><th>Reviewer</th><th>Claimed</th><th>On hold</th><th>Claimed over 4h</th></tr>${wl.reviewers.map((r) => `<tr><td>${esc(r.reviewer_id)}</td><td>${r.claimed}</td><td>${r.on_hold}</td><td>${r.stale_claims}</td></tr>`).join("")}</table>` : '<p class="muted small">Nobody holds anything.</p>'}
        </div>
        <div class="card"><h3>Our status vs the provider's</h3>
          ${rc.open_findings.map((f) => `<div class="banner error" style="margin-top:.5rem">${esc(f.message)} <code>${esc(f.withdrawal_id.slice(0, 8))}</code></div>`).join("") || '<p class="muted small">Nothing stuck. An approved payout the provider never acknowledges shows up here after 30 minutes, when the scheduled reconciliation runs.</p>'}
          ${rc.refused_provider_events.map((e) => `<div class="banner info" style="margin-top:.5rem">Refused provider message <code>${esc(e.event_id)}</code>: "${esc(e.reported_status)}" (${esc(e.outcome.replaceAll("_", " "))})</div>`).join("")}
        </div>
      </div>
      <div class="grid-2">
        <div class="card"><h3>Flagged for a possible SAR</h3>
          <table><tr><th>Reference</th><th>Amount</th><th>Why</th></tr>
          ${sars.body.map((s) => `<tr class="clickable" data-id="${esc(s.withdrawal_id)}"><td>${esc(s.external_reference)}</td><td>${usd(s.amount_cents)}</td><td class="small">${esc(s.sar_reasons.map(reasonLabel).join("; "))}</td></tr>`).join("")}
          </table></div>
        <div class="card"><h3>Latest human decisions</h3>
          ${decisions.body.length ? `<table><tr><th>Reference</th><th>Recommended</th><th>Decided</th><th>By</th><th></th></tr>${decisions.body.map((d) => `<tr class="clickable" data-id="${esc(d.withdrawal_id)}"><td>${esc(d.external_reference)}</td><td>${pill(d.recommendation)}</td><td>${pill(d.outcome)}</td><td>${esc(d.decided_by)}</td><td>${d.overrode ? pill("hold", "overrode") : ""}</td></tr>`).join("")}</table>` : '<p class="muted small">No decisions yet.</p>'}
        </div>
      </div>
      ${alerts}
      ${tradeCard()}
      ${documents}
      ${adminSim}
    </div>`;
  main().querySelectorAll("tr[data-id]").forEach((row) => row.addEventListener("click", () => openOnDesk(row.dataset.id)));
  wireAdminSim();
  wireAlerts();
  wireDocuments();
  wireTrades();
}

function needSelection(title) {
  main().innerHTML = `<div class="card empty"><h2>${esc(title)}</h2><p>Pick a withdrawal on the review desk or the scoreboard first.</p></div>`;
}

// ---------- Routing ----------

const views = { scoreboard: renderScoreboard, desk: renderDesk, audiences: renderAudiences, audit: renderAudit, ops: renderOps };

async function route() {
  const tab = (location.hash || "#scoreboard").slice(1);
  document.querySelectorAll(".tabs a").forEach((a) => a.classList.toggle("active", a.dataset.tab === tab));
  try {
    await (views[tab] ?? renderScoreboard)();
  } catch (error) {
    main().innerHTML = `<div class="card banner error"><b>Something went wrong:</b> ${esc(error.message)}</div>`;
  }
}

document.getElementById("log-toggle").addEventListener("click", () => {
  const log = document.getElementById("log");
  log.hidden = !log.hidden;
});
document.getElementById("log-clear").addEventListener("click", () => {
  document.getElementById("log-list").innerHTML = "";
  state.calls = 0;
  document.getElementById("log-count").textContent = "0";
});
document.getElementById("load-batch").addEventListener("click", loadNewBatch);
document.getElementById("reveal").addEventListener("change", (event) => {
  state.reveal = event.target.checked;
  route();
});
window.addEventListener("hashchange", route);
loadEval().finally(route);
