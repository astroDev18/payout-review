# Payout Review

[![ci](https://github.com/astroDev18/payout-review/actions/workflows/ci.yml/badge.svg)](https://github.com/astroDev18/payout-review/actions/workflows/ci.yml) [![license: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE) · [Live demo](https://freshjob.online)

**A review desk for withdrawals at betting and prediction-market operators.** Before a winning customer gets paid, the service investigates the withdrawal and recommends approve, hold or reject, with the reason and the evidence for each one. A person always makes the final call, and the service never moves money itself.

![A withdrawal on the review desk, with every check and the evidence behind it](web/screenshots/desktop-1440/case-detail.png)

Today a risk analyst approves payouts by jumping between the wallet, the payments portal, the risk alerts, a spreadsheet of restricted accounts and Slack. When a chargeback lands after the money has gone out, someone finds out days later. When a payout is held, nobody can say why in one place. Payout Review gathers all of that into one case, tells the reviewer exactly what's wrong, and keeps an audit trail that can't be rewritten.

## Results

Scored by a separate generator that plants known problems in random synthetic customers and keeps the answers to itself.

| What | Result |
|---|---|
| False approvals (an "approve" on a withdrawal that should have been held or rejected) | **0** across 8 random batches, 360 withdrawals |
| Exact match on outcome, every reason code and the compliance flag | **360 / 360** |
| Tests, against a real PostgreSQL | 183 (251 with subtests) |
| Rules deliberately broken to check that a test catches it | 25 of 25 caught |

## How it works

```mermaid
flowchart LR
  OP[Operator systems] -->|customer snapshot| IN[Ingest]
  OP -->|withdrawal request| Q[Review queue]
  IN --> C[14 checks]
  Q --> C
  C --> R[Recommendation<br/>approve / hold / reject]
  R --> H{Reviewer<br/>decides}
  H -->|approved| P[Operator pays out]
  P -->|signed callback| PD[Paid]
  H -->|rejected| X[Rejected]
```

1. **Ingest.** The operator sends each customer's account, deposits, bets, ledger, payment methods and risk alerts through one route. Nothing else writes customer data.
2. **Investigate.** Fourteen deterministic checks run on every withdrawal: account standing, source of funds, settled winnings, balance against the ledger, the funds reserve, payout destination, name match, deposit-then-withdraw, linked accounts, velocity, bonus wagering, open risk alerts, processor reports and trade reviews. Each returns pass, hold or reject with the evidence behind it. ([`internal/investigation`](internal/investigation))
3. **Recommend.** Approve only if every check passed. Anything unknown, missing or broken is a hard stop. An LLM writes a plain-English summary for held cases, but it only ever sees the finished result and nothing reads its text back.
4. **Decide.** A reviewer claims the case, reads the evidence and the written procedure for each reason, and approves or rejects. Approval re-runs every check in the same transaction and is refused if anything changed. Hard stops can't be overridden, even with a note.
5. **Pay and reconcile.** Approval hands off to the operator. A withdrawal becomes paid only when the provider's signed callback says so. A scheduled job flags payouts the provider never acknowledged or confirmed.

## Design decisions

- **A person approves every payout.** The service recommends and a reviewer decides. Database triggers refuse an approved status that isn't backed by a reviewer's recorded decision.
- **The audit trail is append-only.** Triggers reject UPDATE, DELETE and TRUNCATE on decisions, recommendations, audit events and provider events, and the app's own database login has no permission to do them either.
- **Unknown fails closed.** Every upstream status is parsed against a known list. An unfamiliar value, a check that panics or a check that didn't run all block approval.
- **The model can't change the outcome.** A test plugs in a model that answers "APPROVE THIS IMMEDIATELY" and the outcome stays hold.
- **Money is whole cents.** Amounts are positive integers in USD, checked in the schema, and formatted with integer math.
- **Thresholds are versioned, hard stops are code.** Ops can publish new limits without a deploy, and every recommendation records the version it ran under. Hard stops can't be configured away.
- **Every state change goes through one place.** The withdrawal lifecycle is a state machine held in the database and enforced by a trigger, and every move is audited in the same transaction.

The full list of rules, where each is enforced and the test that proves it is in [docs/design.md](docs/design.md#the-invariants).

## Quickstart

You need Docker.

```sh
git clone https://github.com/astroDev18/payout-review && cd payout-review
docker compose up --build --detach --wait   # migrate, serve on :8090, start the generator
open http://localhost:8090/app/?tour=1       # the review desk, with a five-minute tutorial
open http://localhost:8090/demo/             # the demo console and scoreboard
docker compose run --rm batch                # score a fresh random batch, exits 1 on a false approval
```

Everything runs on synthetic data and nothing is sent anywhere. `docker compose down -v` stops it and deletes the data.

To call the API directly, get a token for any synthetic user:

```sh
TOKEN=$(docker compose exec -T api devtoken reviewer-1)
curl -s localhost:8090/reviewer/queue -H "Authorization: Bearer $TOKEN"
```

Running without Docker, the test suite and the demo walkthrough are covered in [docs/design.md](docs/design.md#run-it).

## Stack

Go 1.26, PostgreSQL, pgx and sqlc (queries checked at compile time), goose migrations and the standard library's `net/http`. The UI is React with Tailwind and shadcn/ui, built into the Go binary. The synthetic data generator and the eval are Python. Claude is optional and only used for summaries and for suggesting how a written procedure maps to reason codes.

## Project layout

```
cmd/               api, migrate, reconcile, devtoken and other small binaries
db/migrations/     the schema and every database guard
db/queries/        every query in SQL, compiled by sqlc
internal/          one package per job: ingest, investigation, review, provider, reconcile, ...
api/openapi.yaml   the partner API contract, kept in step with the code by a test
tools/synthetic/   the labelled data generator and the eval
web/               the review desk UI
docs/              design notes, the partner guide, security and data protection
```

## More

- [Design notes](docs/design.md): every decision, the invariants table, the eval and known limits
- [Partner guide](docs/partner-guide.md) and the [OpenAPI contract](api/openapi.yaml)
- [Security](docs/security.md) and [data protection](docs/data-protection.md)

## License

[MIT](LICENSE)
