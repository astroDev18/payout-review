# Partner integration guide

This guide is for operators connecting their wallet, admin system or data warehouse to the
Payout Review API. The [OpenAPI contract](../api/openapi.yaml) is the source of truth; a running
service also serves it at `GET /openapi.yaml`.

## What the service does, and what it never does

You send a withdrawal. The service checks it against your customer's data, recommends approve,
hold or reject with the reasons and evidence, and queues it for one of your reviewers. **It never
pays anything on its own.** A human approves; your payments system sends the money; your payment
provider tells us what happened. A withdrawal is marked `paid` only when the provider confirms it.

```
your systems ──PUT /ingest/customers/{id}──▶ the customer's data, kept current
your wallet ──POST /withdrawals──▶ investigated ──▶ queued ──▶ a reviewer decides
                                                                 │
           ◀──GET /withdrawals/{id}── approved / rejected ◀──────┘
your payments system pays ─▶ your provider ──POST /provider/events──▶ submitted ─▶ paid / failed
```

## Before you start

You'll need:

- **An API key per system.** Your ops admin issues one on **Settings → Accounts → API keys** (or
  `POST /admin/api-keys` with the system's name, e.g. `wallet-prod`). Send it as
  `Authorization: Bearer prk_…`. It's shown once: put it straight into that system's secret
  store. A key carries the `platform` role only, so it can send data and withdrawals and read
  their outcome, never review anything. Everything it sends is recorded as that system. To
  rotate a key, issue the new one, switch over, then revoke the old one; a revoked key is refused
  at once and never comes back.
  (Locally and in tests, a JWT from `devtoken` does the same: an HS256 token with `sub`, `role`,
  `iss` = `identity.example.test`, `aud` = `payout-review-api` and `exp`. Your data warehouse
  uses a read-only `finance_compliance` user.)
- **A webhook secret** shared with your payment provider, for signing callbacks, and one per
  processor adapter if you use their own keys (section 8).
All money is integer cents; all times are UTC (RFC 3339).

## 1. Send the customer's data

**Before go-live, load your existing customers** with `backfill`, through this same endpoint:
one JSON line per customer, `{"customer_id": "…", "snapshot": {…}}`.

```sh
backfill -file customers.ndjson -check                                   # read and check only
PAYOUT_REVIEW_API_KEY=prk_… backfill -api https://<service> -file customers.ndjson
```

Refused lines go to `backfill-refused.ndjson` with the API's reasons. Fix them and run the whole
file again: resending is safe, and lines for one customer are always sent in order.

The checks judge a withdrawal against what you've told us about the customer. Send each
customer's whole picture as one snapshot: account, payment methods, devices, deposits, bets,
bonuses, risk alerts, payouts made before you connected, and the wallet ledger.

```sh
curl -X PUT "$API/ingest/customers/cust-0007" \
  -H "Authorization: Bearer $PLATFORM_TOKEN" -H "Content-Type: application/json" \
  -d '{"full_name":"Ada Lovelace","kyc_status":"verified","account_status":"active",
       "balance_cents":70000,"created_at":"2025-11-25T12:00:00Z","login_id":"user-cust-0007",
       "payment_methods":[{"id":"cust-0007-card","kind":"card","holder_name":"Ada Lovelace",
         "holder_type":"individual","fingerprint":"fp-9a1c","ownership_verified":true,
         "created_at":"2026-05-09T12:00:00Z"}],
       "device_ids":["dev-77"],
       "deposits":[{"id":"dep-1","payment_method_id":"cust-0007-card","amount_cents":90000,
         "status":"settled","created_at":"2026-10-01T12:00:00Z"}],
       "ledger_entries":[
         {"id":"led-1","kind":"deposit","amount_cents":90000,"deposit_id":"dep-1","created_at":"2026-10-01T12:00:00Z"},
         {"id":"led-2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"op-wd-00042","created_at":"2026-11-25T12:00:00Z"}]}'
```

- **It's one atomic write.** If anything in the snapshot is refused, nothing in it is stored.
- **Resending is safe.** Rows are matched by your own IDs and updated in place. Send the
  snapshot again whenever something changes, such as a deposit settling or a chargeback.
  Approval re-runs the checks on the latest data, so a change after review is caught.
- **Nothing is deleted.** If something ends, change its status (for example, an alert to
  `closed`) rather than leaving it out.
- **Ledger entries never change.** Resending one exactly is fine. Changing one is a
  `409 ledger_entry_changed`: post a correcting entry instead, as a real ledger would.
- **IDs belong to one customer.** A payment method, deposit or other row already on file for a
  different customer is a `409 belongs_to_another_customer`. If two customers share a physical
  card, send it as a separate method for each, with the same `fingerprint`: that's how the
  linked-accounts check finds them.
- Deposits and payouts must use one of this customer's payment methods. Ledger links
  (`deposit_id`, `bet_id`, `bonus_id`) must point at rows in the same snapshot.
- **Unfamiliar values are kept.** A `kyc_status` or deposit `status` we don't recognise is stored
  as sent, and the checks block approval until someone looks. Your data is never silently dropped.
- **Say when a status changed, if you know.** `kyc_status_since`, `account_status_since`, and
  `status_since` on a deposit, bet, bonus or alert are optional times. We keep every status a row
  has held, and since when, so a backtest (section 7) can judge an old payout on what was true
  then. Without them, a change is dated when we receive it. A time before the row was created is
  a `422 invalid_timestamp`.
- The stored `balance_cents` must equal the sum of the ledger, or approval is blocked.
- Each snapshot is recorded (who sent it, how many rows of each kind, a hash of the content) in an
  append-only log. The body limit is 1 MB per request.

## 2. Reserve, then submit

Reserve the amount in your ledger first, as a `withdrawal_reserve` entry of `-amount_cents`
carrying your own withdrawal ID, and send it with the customer's snapshot. If the reserve is missing, released or the wrong amount, the
withdrawal is held and can't be approved.

```sh
KEY=$(uuidgen)   # a new key per withdrawal; resend the same one on retry
curl -X POST "$API/withdrawals" \
  -H "Authorization: Bearer $PLATFORM_TOKEN" \
  -H "Idempotency-Key: $KEY" \
  -H "Content-Type: application/json" \
  -d '{"external_reference":"op-wd-00042","customer_id":"cust-0007",
       "payout_method_id":"cust-0007-card","amount_cents":25000,"currency":"USD"}'
```

- `201` means it was received, investigated and queued.
- **Retries are safe.** Resend the same `Idempotency-Key` with the same body and you get the
  original back with `200`, never a second withdrawal. The same key with a different body is a
  `409 idempotency_key_reused`.
- `external_reference` is unique. Reusing one is a `409 duplicate_external_reference`.
- Only `USD` is accepted for now. Amounts run from 1 to 100,000,000 cents.
- Every problem in a bad request comes back at once, each naming the field to fix:

```json
{"status":422,"trace_id":"…","errors":[
  {"field":"amount_cents","code":"invalid_amount","message":"Whole cents, from 1 to 100000000."},
  {"field":"currency","code":"unsupported_currency","message":"Only USD is supported."}]}
```

## 3. Learn the decision

Poll `GET /withdrawals/{id}`. You get the status and every step with its time, but no risk
reasoning.

| `status` | What it means | What your wallet does |
|---|---|---|
| `received`, `queued`, `claimed`, `on_hold` | In review | Keep the reserve |
| `approved` | A reviewer approved it | Send it to your payments system |
| `rejected` | A reviewer rejected it | Release the reserve |
| `submitted` | Your provider acknowledged it | Wait |
| `paid` | Your provider confirmed payment | Done; the reserve is the debit |
| `failed` | Your provider reported failure | Release the reserve; resubmit as a new withdrawal if needed |

`paid`, `rejected` and `failed` are final. A retry after a failure is a new withdrawal, with a new
review.

## 4. Forward provider callbacks

Have your provider post to `POST /provider/events` (or relay its callbacks there), signed with
the shared secret:

```
X-Provider-Signature: hex(HMAC-SHA256(secret, raw request body))
```

```json
{"event_id":"evt_91f2","withdrawal_id":"<our withdrawal id>","status":"paid",
 "failure_code":null,"occurred_at":"2026-11-25T16:02:11Z"}
```

- The `status` values we act on are `received`, `paid` and `failed`.
- **Every authentic event gets a `200`**, so your provider stops retrying. The `outcome` field
  says what happened:
  - `applied`: the status moved.
  - `no_change`: we already had that status, or a late `received` arrived after the final report.
  - `refused_unknown_status`, `refused_unknown_withdrawal`, `refused_illegal_transition`: recorded
    and shown to our ops team, never applied. For example, `paid` on a withdrawal we rejected.
- **Retries are safe.** The same `event_id` returns the first outcome with `duplicate: true`, and
  changes nothing. The same `event_id` with a different body is a `409`.
- A bad or missing signature is a `401`, and nothing is stored.

If we approve a withdrawal and your provider never acknowledges it, our scheduled reconciliation
flags it after 30 minutes. Acknowledged but unconfirmed withdrawals are flagged after 24 hours.
These flags show to our ops team, and to support as `payment_issues`.

## 5. Read decisions and history (data warehouse)

With a `finance_compliance` token, everything here is read-only:

- `GET /compliance/decisions`: every human decision, newest first, with the recommendation it was
  made against and whether the reviewer overrode it.
- `GET /compliance/withdrawals/{id}/audit`: who did what and when, every investigation, the
  decision, and every provider event. The source tables are append-only; nothing can edit them.
- `GET /compliance/sar-candidates`: withdrawals showing patterns that may need a Suspicious
  Activity Report. We flag; your compliance team decides whether to file.

Lists take `limit` (1-100) and `offset`.

## 6. Rules and written procedures

Your risk lead controls two things without a code change. Both are versioned: a change is a new
version with a note, and nothing published can be edited or deleted.

- **Thresholds** (`/policies`): limits, velocity windows, deposit age and the like. Every
  recommendation names the version it ran under in `policy_version` (for example
  `withdrawal.v3`; the built-in set's label is a date). An approval re-runs the checks under the
  version in force at that moment, so a stricter version published mid-review is applied.
- **Procedures** (`/procedures`): for each reason code, what to verify, where to look in your own
  tools, what to do and when to escalate, as four short fields. Reviewers see each one beside its
  reason, and every decision records the versions on screen in `procedure_version_ids`.

Hard stops (identity not verified, account standing, unrecognized statuses, chargebacks) are code,
not thresholds. A publish that names one is refused as `hard_stop_not_configurable`.

Only the `ops_admin` role publishes. Each publish names the version it started from in
`based_on_version`; if someone published since, it's a 409 (`stale_policy` or `stale_procedure`),
and you reload and re-apply. Before publishing thresholds, `POST /policies/preview` with the same
body shows how many recent withdrawals would flip, looser ones first. It writes nothing.

```sh
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"

# The version in force, and every earlier one with what it changed
curl -s localhost:8090/policies -H "$OPS" | jq '.active | {label, thresholds}'

# Change one threshold: start from the version in force, preview it, then publish it
BODY=$(curl -s localhost:8090/policies -H "$OPS" | jq '{case_type: "withdrawal",
  based_on_version: .active.version, note: "Flag claimed cases as stale after 3 hours",
  thresholds: (.active.thresholds + {claim_stale_after_minutes: 180})}')
curl -s -X POST localhost:8090/policies/preview -H "$OPS" -d "$BODY" | jq '{scored, stricter, looser}'
curl -s -X POST localhost:8090/policies -H "$OPS" -d "$BODY" | jq '{label, changes}'

# Write the procedure reviewers see beside one reason (based_on_version 0: none written yet)
curl -s -X POST localhost:8090/procedures -H "$OPS" -d '{
  "case_type": "withdrawal", "reason_code": "deposit_charged_back", "based_on_version": 0,
  "verify": "The dispute status and amount for the deposit named in the reason.",
  "where_to_look": "Your processor portal, Disputes tab.",
  "what_to_do": "Reject while the dispute is open; note the dispute ID.",
  "escalate_when": "The customer has another open dispute, or the amount is over $1,000.",
  "note": "First version"}' | jq '{reason_code, version}'

# Which reasons still have no procedure, and how many open cases each blocks
curl -s localhost:8090/procedures -H "$OPS" | jq '{written, missing, top: .reasons[0]}'
```

`POST /procedures/sop-suggestions` takes your SOP as text and suggests which section fits which
reason code. Nothing is saved: a person confirms each mapping by publishing the procedure with
`from_suggestion`, which records the suggester alongside the publisher. When the deployment has an
Anthropic API key, Claude makes the suggestions; without one, or whenever the model fails, keyword
matching answers instead and `notice` says so.

Autonomy levels 2 and 3 (auto-hold, auto-clear) are settings on a threshold version, off by
default. Auto-clear needs caps and `sign: true`, which records the publisher as its signer. In
this release the settings are stored and guarded, but nothing acts on them yet.

## 7. Backtest last month before you switch anything on

Send a CSV of past withdrawals with what your reviewers decided. You get back how often the
current rules agree, every case where they'd have been stricter or looser, and the reviewer
hours auto-clear would have saved. It writes nothing: the file is read in memory and scored in a
read-only transaction. Only `ops_admin` can run it, in the console under **Backtest** or through
the API.

**The template.** Any column names and decision words work, because you map them. One row per
withdrawal:

| Field | Required | Example |
|---|---|---|
| `withdrawal_id` | yes | `op-wd-00042` |
| `customer_id` | yes | `cust-0007`, as sent to `/ingest` |
| `payout_method_id` | yes | `cust-0007-card` |
| `amount` | yes | `$1,250.00` or `1250.5` (dollars), or `125000` (cents) |
| `requested_at` | yes | When your wallet sent the request, in the format you state |
| `decision` | yes | Your word for it: `Cleared`, `Held`, `Declined`, … |
| `reviewer`, `note` | no | Shown beside each disagreement |

- **Each row is judged as of its `requested_at`.** Rows created later, later status changes
  and later ledger entries are left out, so a chargeback that arrived after the payout doesn't
  count against it. A row we can't judge fairly is reported as "not scored", never as clean. That
  covers a customer we have no data for, a payout method added later, or a status whose earlier
  value we don't know.
- **Nothing is guessed.** Map every decision word to `approve`, `hold` or `reject`; a word left
  unmapped refuses that row. State the date format (`rfc3339`, `iso_local`, `us_24h`, `us_12h`,
  `unix_seconds`). The local formats need a `time_zone` such as `America/Chicago`, and a time the
  clock change makes ambiguous is refused. Amounts with more than two decimals are refused, never
  rounded.
- **Every bad cell comes back at once**, by row and column, and the good rows are still scored.
  A withdrawal listed twice is flagged and scored once.
- **Hours saved** = cases the current policy would auto-clear that your reviewer also approved ×
  your minutes per case. The report prints the formula. Up to 50,000 rows or 25 MB per file.

`POST /ops/backtests/columns?kind=payouts` with just the file suggests a mapping and lists the
decision words it found. This runs the sample file that ships with the service, on the local
stack:

```sh
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"
curl -s localhost:8090/ops/backtests/samples/payouts.csv -H "$OPS" -o payouts.csv

cat > options.json <<'JSON'
{"columns": {"withdrawal_id": "withdrawal_id", "customer_id": "customer_id",
   "payout_method_id": "payout_method_id", "amount": "amount", "requested_at": "requested_at",
   "decision": "decision", "reviewer": "reviewer", "note": "note"},
 "decisions": {"Cleared": "approve", "Held": "hold", "Declined": "reject"},
 "amount_unit": "dollars", "date_format": "rfc3339", "minutes_per_case": 6}
JSON

curl -s -X POST localhost:8090/ops/backtests -H "$OPS" \
  -F "file=@payouts.csv" -F "options=@options.json;type=application/json" \
  | jq '{scored, agreed, stricter, looser, hours: .workload.hours_saved, not_scored_count, bad_row_count}'

# Every row, with the product's recommendation and reasons, as a CSV
curl -s -X POST "localhost:8090/ops/backtests?format=csv" -H "$OPS" \
  -F "file=@payouts.csv" -F "options=@options.json;type=application/json" -o report.csv
```

```json
{"scored": 191, "agreed": 172, "stricter": 5, "looser": 14, "hours": "13.5", "not_scored_count": 1, "bad_row_count": 2}
```

**Declines and chargebacks.** `POST /ops/backtests/reconciliation` takes your processor's
decline report (`declines`: a reference and amount, optionally the customer, reason and date) and
your chargeback tracker (`tracker`: a reference and a status you map to `open` or `resolved`).
Each decline lands in exactly one bucket:
- `already_resolved`: resolved in your tracker;
- `matched`: a deposit on file with that reference, amount and customer;
- `unmatched`: with the reason.

Tracker rows with no decline are `tracker_only`. Hours saved = matched × your minutes per row.

```sh
for f in declines tracker; do curl -s localhost:8090/ops/backtests/samples/$f.csv -H "$OPS" -o $f.csv; done
cat > reconcile.json <<'JSON'
{"decline_columns": {"reference": "merchant_reference", "amount": "amount",
   "customer_id": "customer_id", "reason": "decline_reason"},
 "tracker_columns": {"reference": "reference", "status": "status", "note": "note"},
 "statuses": {"Open": "open", "In review": "open", "Recovered": "resolved", "Closed - won": "resolved"},
 "amount_unit": "dollars", "minutes_per_row": 4}
JSON
curl -s -X POST localhost:8090/ops/backtests/reconciliation -H "$OPS" \
  -F "declines=@declines.csv" -F "tracker=@tracker.csv" -F "options=@reconcile.json;type=application/json" \
  | jq '{matched, already_resolved, unmatched, tracker_only, hours_saved, formula}'
```

## 8. Connect your processors: declines, chargebacks and payout callbacks

Each payment processor plugs in through an **adapter**, which knows three things: how it signs
webhooks, the status words it uses, and its report columns. `GET /processors` lists them:

| Adapter | What it is |
|---|---|
| `generic` | Our own format. Relay any processor into it. |
| `simulator` | The demo's test processor. It signs with a timestamp (`Simulator-Signature: t=…,v1=…`) and uses short codes such as `CB_OPEN`. |
| `aeropay_example` | **An example built from Aeropay's public developer documentation, not a partnership.** The envelope and `ap-signature` header come from the docs; the algorithm, field names and report layout are assumed until we have a real export. |
| `paynearme_example` | **An example built from PayNearMe's public callback documentation, not a partnership.** Form callbacks with a signature parameter are from the docs; the parameter names and signed string are assumed. |

Send webhooks to `POST /processors/{adapter}/events`, signed that adapter's way. The key is
`PROCESSOR_KEYS_<ADAPTER>` (comma-separated, newest first, so a key can rotate), or the provider
secret when none is set. Upload reports to `POST /processors/{adapter}/reports` (ops or platform).

- **Tell us the processor's ID for each deposit.** Send `processor` and
  `processor_transaction_id` on the deposit in your snapshot. Declines and chargebacks are matched
  on that ID first, then on our deposit ID as `reference`. Nothing looser links automatically:
  a row that matches neither becomes an **unmatched** case for a person, with deposits of the same
  amount and day listed as candidates. It is never dropped.
- **A chargeback or decline is a case** on the customer and deposit. The case runs from
  *declined* to *under review* to *resolved* or *written off*, recording the reason code, the
  amount recovered and who adjusted it. While it's open, every one of the customer's open
  withdrawals is a **hard stop**, partial chargebacks included. The checks re-run in the same
  transaction the event arrives in, once per event.
- **A reversal** (`chargeback_reversed`) closes the case. The stop lifts only through the
  re-check that follows.
- **A chargeback after the payout went out** opens an urgent case for your risk lead and a
  reconciliation finding on the withdrawal.
- **A status word the adapter doesn't know is never guessed.** It's recorded, blocks the payouts
  it touches, and is grouped into one case per processor and word, however many deposits carry it.
  The case shows the evidence from the facts on file: when the word was first seen, how many
  deposits, customers and dollars carry it, and each deposit's state before. Ops resolve it by
  publishing what the word means (`POST /processors/{adapter}/status-maps`, with a note), which
  re-applies those facts and re-checks every blocked withdrawal. A model may draft a summary on
  request, citing a record for each claim. The draft is advice only.
- **Out of order** (a `pending` after `settled`): recorded and refused, never applied.
- **The same chargeback by webhook and in the daily report is one fact and one case.** Resending
  a report returns the first summary with `duplicate: true`. A report that disagrees with the
  webhooks opens a discrepancy case. Rows in your tracker but not the report become `tracker_only`
  cases.
- **Payout callbacks** sent through an adapter behave exactly like `/provider/events`:
  deduplicated, and paid only when the processor confirms.
- If payouts get no final status past their window, the scheduled job opens a missing-event case
  for each, closed by the event when it arrives. If five or more go quiet with nothing heard from
  the processor, they become one outage case instead.

On the local stack, this sends a chargeback for a fresh customer, signed the generic way, and
shows the withdrawal stopped:

```sh
API=localhost:8090
PLATFORM="Authorization: Bearer $(docker compose exec -T api devtoken platform-wallet)"
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"
SECRET=local-demo-provider-secret-not-for-production
C=guide-$RANDOM

curl -s -X PUT "$API/ingest/customers/$C" -H "$PLATFORM" -H "Content-Type: application/json" -d '{
  "full_name":"Ada Lovelace","kyc_status":"verified","account_status":"active","balance_cents":70000,
  "created_at":"2025-11-25T12:00:00Z","login_id":"user-'$C'",
  "payment_methods":[{"id":"'$C'-card","kind":"card","holder_name":"Ada Lovelace","holder_type":"individual",
    "fingerprint":"fp-'$C'","ownership_verified":true,"created_at":"2026-05-09T12:00:00Z"}],
  "device_ids":["dev-'$C'"],
  "deposits":[{"id":"'$C'-dep","payment_method_id":"'$C'-card","amount_cents":90000,"status":"settled",
    "created_at":"2026-10-01T12:00:00Z","processor":"generic","processor_transaction_id":"tx-'$C'"}],
  "ledger_entries":[
    {"id":"'$C'-l1","kind":"deposit","amount_cents":90000,"deposit_id":"'$C'-dep","created_at":"2026-10-01T12:00:00Z"},
    {"id":"'$C'-l2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"'$C'-wd","created_at":"2026-11-25T12:00:00Z"}]}' >/dev/null

W=$(curl -s -X POST $API/withdrawals -H "$PLATFORM" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"external_reference":"'$C'-wd","customer_id":"'$C'","payout_method_id":"'$C'-card","amount_cents":20000,"currency":"USD"}' | jq -r .id)

BODY='{"event_id":"evt-'$C'","kind":"deposit","item_id":"cb-'$C'","transaction_id":"tx-'$C'","status":"charged_back","amount_cents":90000,"reason_code":"10.4","occurred_at":"2026-11-26T10:00:00Z"}'
SIG=$(printf %s "$BODY" | openssl dgst -sha256 -hmac "$SECRET" -hex | awk '{print $NF}')
curl -s -X POST $API/processors/generic/events -H "X-Provider-Signature: $SIG" -d "$BODY" \
  | jq -c '.results[0] | {outcome, matched: .cases[0].kind, withdrawals_rechecked}'

curl -s $API/ops/withdrawals/$W -H "$OPS" | jq -c '{can_be_approved, reasons: [.recommendation.checks[].reasons[].code]}'
```

```json
{"outcome":"applied","matched":"chargeback","withdrawals_rechecked":1}
{"can_be_approved":false,"reasons":["deposit_charged_back","payout_method_never_deposited","processor_case_open"]}
```

## 9. Account actions, written back to your admin

Any case can propose an action on the customer's account: restrict, lift a restriction, add a flag
(for example `financial_integrity` or `qr_never`) or add a note. A person allowed to approve that
kind of action approves it. Only then does the service write it to your admin system, through an
adapter you provide: the `OperatorAdmin` interface in `internal/actions/admin.go`, with a
admin simulator as the example. **The service never acts on an account on its own.**

- **Who approves.** Restrict, unrestrict, ordinary flags and notes: a reviewer or ops, never the
  person who proposed it. Responsible-gaming and SAR actions, including any action proposed from a
  case flagged for a possible SAR, need Compliance by name. Rejecting withdrawals needs a named
  reviewer. None of these can be cleared automatically, at any autonomy level. A database trigger
  refuses an approval without such a person, whatever the code does.
- **Evidence is copied at proposal time.** The approver sends back the `evidence_hash` they were
  shown; if the evidence changed since, the approval is refused with `evidence_changed`.
- **Rejecting needs a note**, as with withdrawals.
- **Conflicts.** While a restrict is open for a customer, an unrestrict is refused (409, naming the
  open action), and the other way round; both cases are linked. Lifting a restriction while a
  document case is open needs an override note.
- **Write-back happens after the approval commits**, by a worker, never inside the approver's
  request. Every attempt carries the action's idempotency key, so your admin should apply a key
  once however often it arrives. Timeouts and unrecognised answers are retried with backoff (5
  attempts); then a "write-back failed" case opens for ops, who can send it again, record that
  they applied it by hand, or dismiss it. Until your admin confirms, the action shows as approved,
  not applied; nothing is assumed to have succeeded.
- **Your admin's answers.** `applied`; `already_in_state` (recorded, nothing changed); and
  `customer_closed` (the account closed between approval and write-back, so a case is raised).
- **Reconcile.** The hourly job compares every account we approved an action on with your admin
  and records a finding for each difference, in either direction: restricted behind our back, or
  a restriction we approved since lifted. `GET /account-findings` lists them with the write-back
  queue.
- **No admin API?** Start the service with `OPERATOR_ADMIN=manual` (a pilot's default). Approved
  actions then wait for a person to apply them in your admin and confirm with
  `POST /account-actions/{id}/confirm`; the audit trail is the same.
- **Your admin's API: the bridge.** To have approved actions written back automatically, expose
  two endpoints, on your admin itself or on a thin service in front of it, over HTTPS with a
  bearer token we hold (`OPERATOR_ADMIN=http`, `OPERATOR_ADMIN_URL`, `OPERATOR_ADMIN_TOKEN`):

  | Call | Body | Answer (200 only) |
  |---|---|---|
  | `POST {base}/changes`, with `Idempotency-Key` repeating the body's key | `{"idempotency_key", "action_id", "customer_id", "action", "flag"?, "note"?, "bonus_id"?}` | `{"outcome": "applied" \| "already_in_state" \| "customer_closed", "account": {…}}` |
  | `GET {base}/accounts/{customer_id}` | | `{"customer_id", "status": "active" \| "restricted" \| "closed", "flags": […], "voided_bonuses": […]}` |

  The same key must always get its first answer, applied once. Anything else (another status
  code, a field or outcome we don't know, an account for another customer, no answer within 10 s)
  counts as **not applied** and is retried. `internal/actions/bridge.go` has a reference server.
  Before switching it on, run the conformance check against your sandbox:
  `OPERATOR_ADMIN_TOKEN=… admincheck -url https://<sandbox bridge> -account <sandbox account>`. It
  restricts and unrestricts that account and checks each guarantee above; keep `manual` until
  every step passes.
- **Declines and chargebacks.** When one lands on a customer with withdrawals pending, the service
  proposes rejecting them, with the dispute and the withdrawals as evidence. A reviewer approves
  it by name; each withdrawal is then rejected as that reviewer's own decision.

Continuing the example in section 8, with the same shell variables: the chargeback has already
proposed rejecting the pending withdrawal. A reviewer proposes restricting the account; because a
chargeback is a SAR reason, only Compliance may approve it:

```sh
R1="Authorization: Bearer $(docker compose exec -T api devtoken reviewer-1)"
COMPLIANCE="Authorization: Bearer $(docker compose exec -T api devtoken compliance-analyst)"

# The chargeback proposed rejecting the pending withdrawal. Nothing is rejected yet.
REJ=$(curl -s "$API/account-actions" -H "$R1" | jq -r --arg c "$C" '.[] | select(.customer_id==$c and .action=="reject_withdrawals") | .id')
curl -s $API/account-actions/$REJ -H "$R1" | jq -c '{action, status, named_approver_required, proposed_by, withdrawal_ids: (.withdrawal_ids|length)}'

# A reviewer proposes restricting the account from the withdrawal's case.
A=$(curl -s -X POST $API/cases/$W/account-actions -H "$R1" -H "Content-Type: application/json" \
  -d '{"action":"restrict","reason":"Chargeback on the only deposit; stop payouts while we look."}' | jq -r .action_id)
curl -s $API/account-actions/$A -H "$R1" | jq -c '{category, approver_roles, may_approve, why_not}'

# Compliance approves it on the evidence they were shown. The write-back follows the commit.
curl -s -X POST $API/account-actions/$A/claim -H "$COMPLIANCE" >/dev/null
HASH=$(curl -s $API/account-actions/$A -H "$COMPLIANCE" | jq -r .evidence_hash)
curl -s -X POST $API/account-actions/$A/decision -H "$COMPLIANCE" -H "Content-Type: application/json" \
  -d '{"outcome":"approve","evidence_hash":"'$HASH'"}' | jq -c '{status, applied, write_back_state}'
sleep 6
curl -s $API/account-actions/$A -H "$COMPLIANCE" | jq -c '{status, applied, write_back_state}'

# A reviewer approves rejecting the withdrawal: it is rejected as their own decision.
curl -s -X POST $API/account-actions/$REJ/claim -H "$R1" >/dev/null
HASH=$(curl -s $API/account-actions/$REJ -H "$R1" | jq -r .evidence_hash)
curl -s -X POST $API/account-actions/$REJ/decision -H "$R1" -H "Content-Type: application/json" \
  -d '{"outcome":"approve","evidence_hash":"'$HASH'"}' | jq -c '{status}'
curl -s $API/ops/withdrawals/$W -H "$OPS" | jq -c '{status, decided_by: .decision.decided_by}'
```

```json
{"action":"reject_withdrawals","status":"proposed","named_approver_required":true,"proposed_by":"account-actions","withdrawal_ids":1}
{"category":"sar","approver_roles":["finance_compliance"],"may_approve":false,"why_not":"This action needs approval by Compliance."}
{"status":"approved","applied":false,"write_back_state":"pending"}
{"status":"applied","applied":true,"write_back_state":"applied"}
{"status":"applied"}
{"status":"rejected","decided_by":"reviewer-1"}
```

The third line is the approval's answer, before the write-back; the fourth is a few seconds later,
once the simulated admin confirmed it. The demo console's admin simulator panel can make the admin time out,
change its API or close an account, to show the retries and the failed case.

## 10. Alerts from your risk systems and Slack

Send alerts from your risk systems (geolocation, KYC, velocity, anything) to `POST /alerts`, or
let the service read a Slack channel. Each alert becomes a case with an owner, a severity, an SLA
and an outcome. **None is dropped**, and none decides anything on its own.

- **Signing.** `X-Alert-Signature: t=<unix seconds>,v1=<hex>`, where v1 is HMAC-SHA256 of
  `<t>.<raw body>` with your alert key (`ALERT_WEBHOOK_KEYS`, comma-separated to rotate). A request
  over 5 minutes off, unsigned or malformed is refused and counted on the intake page.
- **Deduplication.** `source` and `source_id` identify an alert. Sent again unchanged, it is a
  `duplicate`; changed, an `updated`, and that reopens its case if it was closed, audited. A new
  ID with the same source, kind, customer and title joins the open case as `grouped`: a burst of
  100 is one case with a count of 100.
- **Severity is policy.** Each kind has a severity and each severity an SLA (30 minutes, 2, 8 and
  24 hours by default). Ops change them by publishing a new version with a note
  (`POST /alert-policies`). A kind the policy doesn't know still opens a case, marked
  unrecognised, at high severity.
- **Triage.** `GET /alerts` lists open alerts, most severe first, then oldest, flagging any past
  its SLA. Reviewers claim and close them through the case routes with `actioned` or `dismissed`
  and a note.
- **Withdrawals.** An open alert holds that customer's withdrawals (`open_risk_alert`); closing it
  re-checks them. An alert for a customer you haven't sent yet opens anyway, and is linked when
  you ingest them (`alerts_linked` in the answer).
- **What we know.** Each case shows how many accounts share the customer's address, whether they
  hold more than one account (by address, device or payment method), and whether the name on
  their payment methods matches the account. Send `address` in the customer snapshot for the
  first. A fact that can't be computed says "not available", never "no".
- **Slack.** Give the service a signing secret, a bot token and each channel's patterns
  (`SLACK_SIGNING_SECRETS`, `SLACK_BOT_TOKEN`, `SLACK_CHANNELS`), and point your Slack app's Events
  API at `POST /slack/events`. A message no pattern reads becomes an "unparsed alert" case. Edits
  and deletions are recorded; a deletion never deletes the case. When a case closes, its outcome
  is posted to the message's thread, retried with backoff while Slack is down; the intake page
  (`GET /alerts/intake`) shows the lag. The demo runs a simulated channel; nothing reaches a real
  Slack.

Two accounts at one address, an alert on the second, and its withdrawal held until a reviewer
closes the alert:

```sh
API=localhost:8090
PLATFORM="Authorization: Bearer $(docker compose exec -T api devtoken platform-wallet)"
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"
KEY=local-demo-provider-secret-not-for-production   # locally, alerts are signed with the provider secret
C=guide-$RANDOM

# Two accounts at one address (spelled differently), the second with a pending withdrawal.
customer() { # id, address line
  curl -s -X PUT "$API/ingest/customers/$1" -H "$PLATFORM" -H "Content-Type: application/json" -d '{
    "full_name":"Ada Lovelace","kyc_status":"verified","account_status":"active","balance_cents":70000,
    "created_at":"2025-11-25T12:00:00Z","login_id":"user-'$1'",
    "address":{"line1":"'"$2"'","city":"Springfield","postal_code":"62701","country":"US"},
    "payment_methods":[{"id":"'$1'-card","kind":"card","holder_name":"Ada Lovelace","holder_type":"individual",
      "fingerprint":"fp-'$1'","ownership_verified":true,"created_at":"2026-05-09T12:00:00Z"}],
    "device_ids":["dev-'$1'"],
    "deposits":[{"id":"'$1'-dep","payment_method_id":"'$1'-card","amount_cents":90000,"status":"settled","created_at":"2026-10-01T12:00:00Z"}],
    "ledger_entries":[
      {"id":"'$1'-l1","kind":"deposit","amount_cents":90000,"deposit_id":"'$1'-dep","created_at":"2026-10-01T12:00:00Z"},
      {"id":"'$1'-l2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"'$1'-wd","created_at":"2026-11-25T12:00:00Z"}]}' | jq -c '{customer_id, alerts_linked}'
}
N=${C#guide-}   # a fresh address on each run
customer $C-a "$N High St., Apt 4"
customer $C "$N HIGH ST APT 4"
W=$(curl -s -X POST $API/withdrawals -H "$PLATFORM" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"external_reference":"'$C'-wd","customer_id":"'$C'","payout_method_id":"'$C'-card","amount_cents":20000,"currency":"USD"}' | jq -r .id)

# Your risk system sends an alert, signed: t is unix seconds, v1 is HMAC-SHA256 of "<t>.<body>".
alert() {
  T=$(date +%s)
  SIG=$(printf %s "$T.$1" | openssl dgst -sha256 -hmac "$KEY" -hex | awk '{print $NF}')
  curl -s -X POST $API/alerts -H "X-Alert-Signature: t=$T,v1=$SIG" -H "Content-Type: application/json" -d "$1"
}
BODY='{"source":"geocomply","source_id":"gc-'$C'","kind":"geolocation","customer_id":"'$C'","title":"Login from a blocked state","occurred_at":"2026-11-27T12:00:00Z"}'
ACK=$(alert "$BODY"); echo "$ACK" | jq -c '{outcome, severity, count, withdrawals_rechecked}'
A=$(echo "$ACK" | jq -r .case_id)
alert "$BODY" | jq -c '{outcome, count}'     # the same alert again: a duplicate, no new case

# The open alert holds the withdrawal, and the case shows what we know about the customer.
curl -s $API/ops/withdrawals/$W -H "$OPS" | jq -c '{reasons: [.recommendation.checks[].reasons[].code]}'
curl -s $API/cases/$A -H "$OPS" | jq -c '.alert.enrichment | {address: .shared_address.accounts, multiple: .multiple_accounts.answer, names: .name_on_payment.answer}'

# A reviewer claims it and closes it with an outcome and a note; the withdrawal is re-checked.
R1="Authorization: Bearer $(docker compose exec -T api devtoken reviewer-1)"
curl -s -X POST $API/cases/$A/claim -H "$R1" >/dev/null
curl -s -X POST $API/cases/$A/resolve -H "$R1" -H "Content-Type: application/json" \
  -d '{"outcome":"dismissed","note":"VPN exit node; the customer is in Illinois per their KYC."}' | jq -c '{status: .case.status}'
curl -s $API/ops/withdrawals/$W -H "$OPS" | jq -c '{reasons: [.recommendation.checks[].reasons[].code]}'
```

```json
{"customer_id":"guide-30898-a","alerts_linked":0}
{"customer_id":"guide-30898","alerts_linked":0}
{"outcome":"opened","severity":"medium","count":1,"withdrawals_rechecked":1}
{"outcome":"duplicate","count":1}
{"reasons":["open_risk_alert"]}
{"address":2,"multiple":"yes","names":"match"}
{"status":"dismissed"}
{"reasons":[]}
```

The two addresses are spelled differently and still count as one. The demo console's Ops tab
sends alerts, bursts and unsigned requests, and posts, edits and deletes simulated Slack messages.

## 11. Asking customers for documents

Any case on a customer can ask them for documents: a photo ID, a selfie, proof of address or a bank
statement (`POST /cases/{id}/document-requests`). The request goes to your KYC vendor, which
collects and checks the files. **No document is ever stored here**: we keep the vendor's reference,
its pass or fail per check, and who looked.

- **Your vendor.** One adapter interface (`documents.KYCVendor`: create a request, fetch results,
  fetch a viewing link) covers any vendor; the demo uses a simulator. Until your vendor's adapter
  is connected, a pilot runs with `KYC_VENDOR=off` and `HELPDESK=off`: asking for documents is
  refused (`503 no_vendor`) rather than queued for a vendor that will never answer, and messages
  can't be sent from here. A viewing link is fetched
  fresh each time a reviewer opens a document, expires within minutes, is never stored or cached
  (`Cache-Control: no-store`), and each view is audited.
- **The deadline** (1 to 60 days) starts when the vendor has the request. While the vendor isn't
  answering, the request shows "waiting on vendor", reminders pause, nothing expires, and once it
  answers the deadline moves by the time it was down, audited.
- **Review.** When every document has arrived, a reviewer claims the request and answers a
  checklist per document: name, expiry, address, and the bank account against the payout method.
  Each answer is recorded with the reviewer. Where they disagree with the vendor, the reviewer's
  answer stands and the disagreement is recorded. A document is accepted only when every check
  passed, or rejected with a reason.
- **Outcome.** Closing the review with every document accepted can propose lifting a restriction
  (`propose_unrestrict`), which someone other than the reviewer approves (section 9). A rejected
  document opens a follow-up request for it, with a message drafted from the reviewer's reason.
- **Customer messages** are drafted from your templates (request, reminder, follow-up) and reach
  the customer, through your helpdesk adapter (`documents.Helpdesk`; Zendesk-shaped in the
  demo), **only when a person presses send** (`POST /messages/{id}/send`), optionally with edits.
  The sender and the exact text are recorded. A failed send keeps the draft; sending again never
  sends twice. Ops publish the wording as versions with a note (`POST /message-templates`); the
  internal reason for a request is never a placeholder.
- **Expiry.** A request past its deadline becomes `expired`, never "fine", and opens a task for
  your risk lead (`GET /document-tasks/{id}`).
- **Sent another way.** If a customer emails a document, upload it to the vendor yourself and
  attach the vendor's reference to the request with a note
  (`POST /document-requests/{id}/items/{item}/attach`).

A request from a withdrawal case, the customer uploading through the (simulated) vendor, a reviewer
checking and accepting both documents, an unrestrict proposed for someone else to approve, and the
request message sent:

```sh
API=localhost:8090
PLATFORM="Authorization: Bearer $(docker compose exec -T api devtoken platform-wallet)"
REVIEWER="Authorization: Bearer $(docker compose exec -T api devtoken reviewer-1)"
C=docs-$RANDOM

# A customer with a pending withdrawal; its case is where the request starts.
curl -s -X PUT "$API/ingest/customers/$C" -H "$PLATFORM" -H "Content-Type: application/json" -d '{
  "full_name":"Grace Hopper","kyc_status":"verified","account_status":"active","balance_cents":70000,
  "created_at":"2025-11-25T12:00:00Z","login_id":"user-'$C'",
  "payment_methods":[{"id":"'$C'-bank","kind":"bank_account","holder_name":"Grace Hopper","holder_type":"individual",
    "fingerprint":"fp-'$C'","ownership_verified":true,"created_at":"2026-05-09T12:00:00Z"}],
  "deposits":[{"id":"'$C'-dep","payment_method_id":"'$C'-bank","amount_cents":90000,"status":"settled","created_at":"2026-10-01T12:00:00Z"}],
  "ledger_entries":[
    {"id":"'$C'-l1","kind":"deposit","amount_cents":90000,"deposit_id":"'$C'-dep","created_at":"2026-10-01T12:00:00Z"},
    {"id":"'$C'-l2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"'$C'-wd","created_at":"2026-11-25T12:00:00Z"}]}' >/dev/null
W=$(curl -s -X POST $API/withdrawals -H "$PLATFORM" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"external_reference":"'$C'-wd","customer_id":"'$C'","payout_method_id":"'$C'-bank","amount_cents":20000,"currency":"USD"}' | jq -r .id)

# Ask for a photo ID and a bank statement. The reason is internal; the message is only a draft.
R=$(curl -s -X POST $API/cases/$W/document-requests -H "$REVIEWER" -H "Content-Type: application/json" -d '{
  "documents":["photo_id","bank_statement"],"reason_code":"restriction_review","deadline_days":7,
  "reason":"Restricted after a chargeback; confirm identity before lifting.","propose_unrestrict":true}')
ID=$(echo "$R" | jq -r .request_id); MSG=$(echo "$R" | jq -r .message_id)

# The worker hands it to the vendor within a few seconds; the deadline starts then.
wait_for() { for i in $(seq 30); do
  P=$(curl -s $API/document-requests/$ID -H "$REVIEWER"); [ "$(echo "$P" | jq -r "$1")" = true ] && return; sleep 1; done; exit 1; }
wait_for '.request.vendor.request_id != null'
echo "$P" | jq -c '.request | {status, waiting_on, deadline}'

# The customer uploads both (the demo plays the vendor); the worker collects the results.
VR=$(echo "$P" | jq -r .request.vendor.request_id)
for K in photo_id bank_statement; do
  curl -s -X POST $API/demo/kyc/upload -H "Content-Type: application/json" -d '{"vendor_request_id":"'$VR'","kind":"'$K'"}' >/dev/null
done
wait_for '.request.status == "received"'

# A reviewer claims it, answers every check on each document, and accepts both.
curl -s -X POST $API/document-requests/$ID/claim -H "$REVIEWER" >/dev/null
for ITEM in $(echo "$P" | jq -r '.items[] | @base64'); do
  I=$(echo "$ITEM" | base64 --decode | jq -r .id)
  for CHECK in $(echo "$ITEM" | base64 --decode | jq -r '.checklist[].check'); do
    curl -s -X POST $API/document-requests/$ID/items/$I/checks -H "$REVIEWER" -H "Content-Type: application/json" \
      -d '{"check":"'$CHECK'","result":"pass"}' >/dev/null
  done
  curl -s -X POST $API/document-requests/$ID/items/$I/decision -H "$REVIEWER" -H "Content-Type: application/json" \
    -d '{"outcome":"accept"}' | jq -c --arg i "$I" '.items[] | select(.id == ($i | tonumber)) | {kind, state, decided_by}'
done

# Closing proposes lifting the restriction; the reviewer can't approve it themselves.
curl -s -X POST $API/document-requests/$ID/resolve -H "$REVIEWER" -H "Content-Type: application/json" \
  -d '{"note":"ID and statement match the account and the payout method."}' | jq -c '.resolved | {outcome, proposal: .proposal.outcome}'

# A person sends the request message (late, in this example): their name and the text are recorded.
curl -s -X POST $API/messages/$MSG/send -H "$REVIEWER" -H "Content-Type: application/json" -d '{}' | jq -c '.message | {state, sent_by, ticket_id}'
```

Expected output (IDs, times and ticket numbers differ):

```
{"status":"requested","waiting_on":"customer","deadline":"2026-12-04T19:39:14.289719Z"}
{"kind":"photo_id","state":"accepted","decided_by":"reviewer-1"}
{"kind":"bank_statement","state":"accepted","decided_by":"reviewer-1"}
{"outcome":"accepted","proposal":"proposed"}
{"state":"sent","sent_by":"reviewer-1","ticket_id":"ZD-b35c64c4"}
```

## 12. Trades, promos and trade reviews

Send your trading platform's markets, promo terms and trades. Every customer with new trades is
checked, and suspicious trading becomes a **trade review** case with its evidence: the trades, the
promo terms in force, and the checks that flagged it. It replaces tagging ops in Slack and waiting.

- **Markets** (`PUT /ingest/markets/{id}`): a name, a `market_type` (what promo terms name as
  eligible, e.g. `match_odds`) and a status: `open`, `settled` or `void`. Voiding is final: the
  market's trades stop counting, and the checks re-run for the customers it affects.
- **Promo terms** (`PUT /ingest/promos/{id}`): the turnover multiple, eligible market types and
  minimum price, in force from `effective_from`. Changed terms become a new version from a later
  moment; a trade is always judged under the version in force when it was placed, and backdated
  terms are refused. Send `promo_id` on the bonus in the customer snapshot.
- **Trades** (`POST /ingest/trades`, up to 5,000 per request, any customers; or `trades` in the
  customer snapshot): market, side (`buy` to back, `sell` to lay), stake, decimal price, time and
  promo. A trade never changes: resent unchanged it's a duplicate, changed it's refused. Send the
  customer and the market first. A batch is stored and checked in one transaction.
- **The checks**, deterministic, each with reasons, the trades it names, and its evidence:
  - *Promo turnover met*: each bonus you released had its turnover met, counting only trades on
    eligible markets, at or above the minimum price, not on a voided market, and not traded through.
  - *Trading through*: both sides of one market within the window, cancelling the risk.
  - *Opposing positions across linked accounts*: customers sharing a device, payment method or
    address on opposite sides of a market within the window. Each gets a review, linked to the
    others, with one shared evidence view.
  - *Stake size* against the customer's median, or a new-customer limit.
  A promo trade with no terms in force, or no bonus under that promo, fails closed. The thresholds
  are published versions (`GET /trade-rules`, ops publish with `POST /trade-rules`).
- **The review** holds the customer's withdrawals (`trade_review_open`) until a person decides it.
  New findings join the open review as another run of the checks; nothing closes it but a
  decision. A reviewer claims it, then decides or escalates it to a named ops owner, who gets an
  SLA and a Slack notice (retried while Slack is down). An escalation past its SLA is shown to the
  risk lead (`GET /trade-reviews?state=overdue`) and stays open.
- **Outcomes**: `no_action`, `void_promo` (with the bonus) or `restrict_proposed`. The last two
  only propose an account action (section 9), approved by someone else and written back to your
  admin.

A $100 bonus released with $200 of its $500 turnover really met: the review opens when you
release it, holds the withdrawal, and an ops owner decides to void the promo:

```sh
API=localhost:8090
PLATFORM="Authorization: Bearer $(docker compose exec -T api devtoken platform-wallet)"
REVIEWER="Authorization: Bearer $(docker compose exec -T api devtoken reviewer-1)"
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"
C=trader-$RANDOM

# A market of each type, and the promo's terms: 5x turnover on match odds at 1.50 or more.
for M in "$C-mo match_odds" "$C-cs correct_score"; do set -- $M
  curl -s -X PUT $API/ingest/markets/$1 -H "$PLATFORM" -H "Content-Type: application/json" \
    -d '{"name":"Market '$1'","market_type":"'$2'","status":"open"}' >/dev/null
done
curl -s -X PUT $API/ingest/promos/welcome-$C -H "$PLATFORM" -H "Content-Type: application/json" \
  -d '{"name":"Welcome offer","turnover_multiple":5,"eligible_market_types":["match_odds"],"min_price":1.5,"effective_from":"2026-01-01T00:00:00Z"}' | jq -c

# The customer, with an active $100 bonus under the promo and a pending withdrawal. customer()
# resends the snapshot with the bonus in a given status.
customer() {
  curl -s -X PUT "$API/ingest/customers/$C" -H "$PLATFORM" -H "Content-Type: application/json" -d '{
    "full_name":"Ada Trader","kyc_status":"verified","account_status":"active","balance_cents":70000,
    "created_at":"2025-11-25T12:00:00Z","login_id":"user-'$C'",
    "payment_methods":[{"id":"'$C'-card","kind":"card","holder_name":"Ada Trader","holder_type":"individual",
      "fingerprint":"fp-'$C'","ownership_verified":true,"created_at":"2026-05-09T12:00:00Z"}],
    "deposits":[{"id":"'$C'-dep","payment_method_id":"'$C'-card","amount_cents":90000,"status":"settled","created_at":"2026-10-01T12:00:00Z"}],
    "bonuses":[{"id":"'$C'-bonus","amount_cents":10000,"wagering_required_cents":50000,"wagered_cents":50000,
      "status":"'$1'","granted_at":"2026-11-20T12:00:00Z","promo_id":"welcome-'$C'"}],
    "ledger_entries":[
      {"id":"'$C'-l1","kind":"deposit","amount_cents":90000,"deposit_id":"'$C'-dep","created_at":"2026-10-01T12:00:00Z"},
      {"id":"'$C'-l2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"'$C'-wd","created_at":"2026-11-25T12:00:00Z"}]}'
}
customer active >/dev/null
W=$(curl -s -X POST $API/withdrawals -H "$PLATFORM" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"external_reference":"'$C'-wd","customer_id":"'$C'","payout_method_id":"'$C'-card","amount_cents":20000,"currency":"USD"}' | jq -r .id)

# Three promo trades: one counts; one on an ineligible market; one under the minimum price. The
# bonus is still active, so its turnover isn't judged yet.
curl -s -X POST $API/ingest/trades -H "$PLATFORM" -H "Content-Type: application/json" -d '{"trades":[
  {"id":"'$C'-t1","customer_id":"'$C'","market_id":"'$C'-mo","side":"buy","stake_cents":20000,"price":2.1,"placed_at":"2026-11-22T12:00:00Z","promo_id":"welcome-'$C'"},
  {"id":"'$C'-t2","customer_id":"'$C'","market_id":"'$C'-cs","side":"buy","stake_cents":25000,"price":6.5,"placed_at":"2026-11-22T13:00:00Z","promo_id":"welcome-'$C'"},
  {"id":"'$C'-t3","customer_id":"'$C'","market_id":"'$C'-mo","side":"buy","stake_cents":30000,"price":1.12,"placed_at":"2026-11-22T14:00:00Z","promo_id":"welcome-'$C'"}]}' \
  | jq -c '{accepted, opened: (.trade_reviews.opened | length)}'

# You release the bonus: the snapshot that says so runs the checks, and a review opens.
R=$(customer completed | jq -r '.trade_reviews.opened[0]')

# The review names the reason and holds the withdrawal.
curl -s $API/trade-reviews/$R -H "$REVIEWER" | jq -c '{status: .case.status, reasons: .review.reasons}'
curl -s $API/ops/withdrawals/$W -H "$OPS" | jq -c '[.recommendation.checks[].reasons[].code] | map(select(. == "trade_review_open"))'

# A reviewer claims it and escalates to a named ops owner; the owner voids the promo. That only
# proposes the account action: someone allowed to approve it does.
curl -s -X POST $API/trade-reviews/$R/claim -H "$REVIEWER" >/dev/null
curl -s -X POST $API/trade-reviews/$R/escalate -H "$REVIEWER" -H "Content-Type: application/json" \
  -d '{"owner_id":"ops-admin","note":"Bonus released on $200 of $500 turnover."}' | jq -c '{status: .case.status, owner: .case.assignee_id, sla: (.review.sla_due_at != null)}'
curl -s -X POST $API/trade-reviews/$R/decision -H "$OPS" -H "Content-Type: application/json" \
  -d '{"outcome":"void_promo","bonus_id":"'$C'-bonus","note":"Turnover never met; void the welcome bonus."}' | jq -c '{outcome: .decided.outcome, proposal: .decided.proposal.outcome, status: .page.case.status}'
```

Expected output:

```
{"promo_id":"welcome-trader-12345","version":1,"created":true}
{"accepted":3,"opened":0}
{"status":"opened","reasons":["promo_turnover_not_met"]}
["trade_review_open"]
{"status":"escalated","owner":"ops-admin","sla":true}
{"outcome":"void_promo","proposal":"proposed","status":"decided"}
```

## 13. The agent: a drafted summary and next step on every held case

When a withdrawal is held or flagged, or an alert or trade review opens, an agent gathers the case's
evidence and a model drafts a short summary, a customer reply and a suggested next step. The case
reaches the reviewer with that work done. **The agent can't decide, approve, restrict, pay or
send**: its suggestion sits below the evidence, labelled "agent suggestion", and never changes the
recommendation, the checks or the queue order.

- **What it reads.** Read-only steps, each an audit event by the agent (the tool, its input, a
  summary of its output): the case and its deterministic evidence panel (the checks, alert
  enrichment, trade checks; never recomputed), the ledger, deposits with what processors last
  said, linked accounts, the customer's earlier cases, and the written procedure for each reason.
  A long history arrives as totals plus the flagged rows.
- **What it may say.** Every claim must cite records from that evidence by ID (`deposit:...`,
  `ledger:...`, `check:...`, `alert:...`). A claim with no citation, or citing a record that isn't
  there, is dropped before display; so is a proposal the procedure doesn't allow (approving past a
  hard stop never is). Each drop is logged and audited.
- **Customer text is data.** Names, alert titles and other text from customers or outside systems
  reach the model only as quoted values inside the evidence, never as instructions; and whatever
  the model says, the guards above decide what's shown.
- **When the model can't answer** (slower than 30 seconds, down, malformed, or over the month's
  budget), the case shows a template summary. Nothing waits on the agent, and a malformed answer is
  never retried in a loop. The same evidence reuses the earlier suggestion; changed evidence marks
  it stale, and a person can re-run it (`POST /cases/{id}/agent/run`).
- **Cost and effect.** Each run's cost is recorded against a monthly cap per deployment
  (`AGENT_MONTHLY_BUDGET_USD`, default 50). `GET /agent/metrics` shows the spend, runs by outcome,
  what was dropped, and analyst time from opening to decision with and without a suggestion ready.
- **The model.** Claude when `ANTHROPIC_API_KEY` is set (`AGENT_MODEL` picks which; `claude-opus-5-5`
  by default). The demo without a key runs a simulated model, labelled as such wherever it shows.

A held withdrawal, its suggestion, and the agent's token refused when it tries to decide:

```sh
API=localhost:8090
PLATFORM="Authorization: Bearer $(docker compose exec -T api devtoken platform-wallet)"
OPS="Authorization: Bearer $(docker compose exec -T api devtoken ops-admin)"
AGENT="Authorization: Bearer $(docker compose exec -T api devtoken agent)"
C=agent-$RANDOM

# A customer whose deposit hasn't settled: the withdrawal is held for a person.
curl -s -X PUT "$API/ingest/customers/$C" -H "$PLATFORM" -H "Content-Type: application/json" -d '{
  "full_name":"Ada Lovelace","kyc_status":"verified","account_status":"active","balance_cents":70000,
  "created_at":"2025-11-25T12:00:00Z","login_id":"user-'$C'",
  "payment_methods":[{"id":"'$C'-card","kind":"card","holder_name":"Ada Lovelace","holder_type":"individual",
    "fingerprint":"fp-'$C'","ownership_verified":true,"created_at":"2026-05-09T12:00:00Z"}],
  "deposits":[{"id":"'$C'-dep","payment_method_id":"'$C'-card","amount_cents":90000,"status":"pending","created_at":"2026-11-26T12:00:00Z"}],
  "ledger_entries":[
    {"id":"'$C'-l1","kind":"deposit","amount_cents":90000,"deposit_id":"'$C'-dep","created_at":"2026-11-26T12:00:00Z"},
    {"id":"'$C'-l2","kind":"withdrawal_reserve","amount_cents":-20000,"withdrawal_reference":"'$C'-wd","created_at":"2026-11-27T12:00:00Z"}]}' >/dev/null
W=$(curl -s -X POST $API/withdrawals -H "$PLATFORM" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"external_reference":"'$C'-wd","customer_id":"'$C'","payout_method_id":"'$C'-card","amount_cents":20000,"currency":"USD"}' | jq -r .id)

# The agent picks it up within seconds (newest cases first). Ask until a suggestion is there.
for i in $(seq 30); do
  S=$(curl -s $API/cases/$W/agent -H "$OPS"); [ "$(echo "$S" | jq -r '.suggestion.state // empty')" = done ] && break; sleep 1
done
echo "$S" | jq -c '{label: .suggestion.label, model: .suggestion.model, proposal: .suggestion.proposal.action,
  cites: [.suggestion.claims[].cites[].id | split(":")[0]] | unique}'

# The agent's own token can read, but every decision, approval or send refuses it.
curl -s -o /dev/null -w "agent reads the case: %{http_code}\n" $API/cases/$W -H "$AGENT"
curl -s -o /dev/null -w "agent tries to decide: %{http_code}\n" -X POST $API/reviewer/withdrawals/$W/decision -H "$AGENT" \
  -H "Content-Type: application/json" -d '{"outcome":"approve"}'
```

Expected output with the demo's simulated model (with Claude, the proposal and wording vary):

```
{"label":"agent suggestion","model":"simulated","proposal":"hold","cites":["check"]}
agent reads the case: 200
agent tries to decide: 403
```

## Reason codes

Each check's result lists `reasons`, each with a stable `code`, a `message` naming the exact
deposit, bet or amount, a `severity` (`hold` or `reject`), and `overridable`. A reason with
`overridable: false` is a **hard stop**: a reviewer can reject or hold, but can never approve past
it. Match on `code`; the message wording may change. The full list is the `ReasonCode` enum in
the contract.

## Errors

| Status | Meaning |
|---|---|
| 401 | Missing, invalid or expired token, or a bad provider signature |
| 403 | Your role can't do this |
| 404 | Not found, or not visible to you |
| 409 | Conflicts with the current state: already claimed, stale evidence, a hard stop, a reused key |
| 422 | Fix the listed fields and resend |

Every response carries `X-Trace-Id`. Quote it to us and we can find the call.
