# Payout Review: security summary

One page for an operator's security reviewer. Everything below is enforced in code or the
database and covered by a test, unless it says otherwise.

## What the service holds, and what it doesn't

**Holds**, sent by the operator through its own API: customer name, account and KYC status, an
optional postal address, payment methods by reference and fingerprint (never a full card or bank
number), device IDs, deposits, bets, bonuses, ledger entries, trades, withdrawals, and processor
events about them. It also holds the cases, decisions and audit history it creates.

**Never holds:** card numbers, bank account numbers, passwords, government ID numbers, or identity
documents. Documents stay with the operator's KYC vendor: the service keeps the vendor's reference
and result only, and a test scans every table, the schema and the logs for document content after
a full run. Viewing links are fetched fresh, expire in minutes, and are never stored or cached.

**No money moves here.** The service recommends; a person decides. It never pays, and changes to a
customer's account reach the operator's admin only after a named person approves them.

## Access

- **Sign-in on a pilot:** per-user accounts with a password (bcrypt) and an authenticator code
  (TOTP, set up at first sign-in). Sessions last 8 hours and end at once on sign-out, a role
  change, a reset or disabling; five failed tries lock an account for 15 minutes, and a refusal
  never says which part was wrong. The operator's ops admin adds people, assigns roles and disables
  them; the database refuses a role change that isn't recorded, and any change to a non-staff
  role. A pilot (`DEPLOYMENT=pilot`) refuses to start with the demo console, which signs anyone in.
- **Every call needs a signed token** with the caller's role; each route names the one permission
  it needs, in one table (`internal/httpapi/server.go`). Webhooks (processors, alerts, Slack) are
  verified by HMAC signature with a time window and key rotation instead.
- **The operator's systems use API keys**, issued by their admin and shown once. Only a SHA-256
  hash of each key's 256-bit secret is stored. A key carries the platform role only (send data and
  withdrawals, never review). Keys are revoked at once and never revived, and the database refuses
  any other change to a key. Issuing and revoking are account events.
- **Partners we call** start safe on a pilot: a person applies approved account actions, and
  documents and messages are off. Simulators are refused. The operator's admin bridge is called
  over HTTPS with a bearer token, and only a 200 with a known answer counts as applied.
  `admincheck` proves its guarantees on the operator's sandbox before it's switched on.
- **Roles:** platform (the operator's systems), reviewer, ops admin, finance and compliance,
  support (tracking only), customer (their own withdrawals), and two in-process actors: the system
  and the agent. Reviewers see a withdrawal's evidence only once they claim it.
- **Separation of duties:** nobody approves an account action they proposed; responsible-gaming,
  SAR and withdrawal-rejecting actions need a named approver. Hard stops (unverified KYC,
  suspended accounts, open chargebacks, unknown processor statuses) can't be overridden.
- **The AI agent reads and drafts only.** A test calls every route that changes anything with the
  agent's token and expects a refusal, and the database refuses it as anyone's decider. Its
  claims must cite records that exist, or they aren't shown. Customer text reaches the model only
  as quoted data.

## Audit

- **Every action is an audit event**: who, what, when, the trace ID and the details. History
  tables refuse updates and deletes by trigger, and the app's database role has no UPDATE, DELETE
  or TRUNCATE right on any of them. A test connects as that role and tries each one on all 44.
- **Write-once copy:** the audit history streams, hash-chained, to write-once storage.
  `auditcheck` recomputes the chain from storage alone and compares it with the live table. It
  finds any edit, deletion, late commit or gap after a restore, even one made by a database
  superuser.
- **Times come from the database's clock**, so a drifting app host can't reorder the record.

## Hosting

- **Hosted demo:** Fly.io (region iad), on synthetic data only, with Postgres on an encrypted Fly
  volume with daily snapshots plus one before every migration.
- **A pilot** is one app and one database per operator, created by `deploy/pilot/create-pilot.sh`,
  sharing nothing with the demo or another operator. Its database is Fly Managed Postgres
  (encrypted at rest, daily backups, point-in-time recovery); a restore is proved by
  `deploy/pilot/restore-drill.sh`, which checks the restored audit history against the
  write-once copy (see `docs/data-protection.md`). It runs in our Fly account under a signed pilot
  agreement, or in the operator's own.
- **Secrets** live only in the host's secret store (`fly secrets`), never in the repository. CI runs
  gitleaks over the whole history on every push.
- **The container** has no shell or package manager, and runs as a non-root user. Deploys drain
  in-flight requests and background work before stopping.
- **Monitoring:** every error is posted to a webhook (Slack or a pager), without case evidence and
  at most once per 5 minutes per message. An uptime check every 10 minutes pages when `/health`
  (app and database) or `/health/workers` (no background loop stuck) fails. Ops and compliance can
  export the audit history, with its hash-chain checkpoints, from the API.
- **CI on every push:** formatting, vet, staticcheck, the race detector, every Go test against real
  Postgres, the API contract, generated-code drift, Python lint and types, the web build, ten
  random labelled batches, every screen with accessibility checks, and a secret scan.

## Not yet in place

- **Restricted database login on the hosted demo:** off, at the operator's request during
  testing. The app's role is enforced and tested in CI and locally.
- **Write-once storage:** local files in the demo. A pilot uses an object store with a
  compliance-mode retention lock.
- **Single sign-on:** sign-in is our own password and authenticator code. SSO with the operator's
  identity provider (OIDC/SAML) comes when a pilot asks for it.
- **The hosted demo's password gate** is available (`DEMO_PASSWORD`) but off for now: the demo
  holds synthetic data only.
- **Penetration test:** not done yet.
- **The operator's KYC vendor and helpdesk:** no real adapter yet. One is built per pilot, once the
  operator names its vendor; until then both are off on a pilot.
- **Mutual TLS to the operator's admin bridge:** a bearer token over HTTPS for now.

## Incident contact

Security reports and incidents: the founder, by email at the address in the pilot agreement,
answered within one business day (four hours during a pilot). Suspected data exposure is reported
to the operator within 24 hours of discovery.
