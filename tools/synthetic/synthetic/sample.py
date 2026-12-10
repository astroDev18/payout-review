"""Writes the sample backtest files that ship with the product, so the demo works before a
prospect sends any data:

    uv run python -m synthetic.sample

It plans a fixed batch (same seed, same date, every time) and writes, under
internal/backtest/sample/: the customers as ingest snapshots, which the demo seeds; a payouts
CSV with the reviewers' decisions; a family E decline report and tracker; and the expected
results, which a Go test checks the backtest reproduces exactly.

Three extra customers carry hindsight traps: a chargeback, an account closure and an alert that
all arrived after the payout was requested. Judged as of the request time, each is clean.
"""

import json
import random
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from synthetic.backtest import (
    CENTRAL,
    PAYOUT_OPTIONS,
    RECONCILIATION_OPTIONS,
    WORDS,
    PayoutRow,
    hours,
    money,
    payout_rows,
    plan_reconciliation,
    render_payouts,
)
from synthetic.profile import DAY, Profile, clean_profile
from synthetic.scenarios import APPROVE, HOLD
from synthetic.world import FIRST_NAMES, LAST_NAMES, snapshot

SEED = 20261031
NOW = datetime(2026, 10, 31, 17, 0, tzinfo=UTC)
CLEAN_EXTRAS = 140
OUT = Path(__file__).resolve().parents[3] / "internal" / "backtest" / "sample"


def hindsight_customers(
    rng: random.Random,
) -> list[tuple[Profile, str, list[dict[str, Any]]]]:
    """Clean at request time; each has something bad dated after it. Each customer comes as the
    snapshots an operator would have sent: the account as it was, then as it is now."""
    out = []
    for n, trap in enumerate(["late_chargeback", "closed_later", "late_alert"], start=1):
        customer_id = f"sample-h{n:02d}"
        profile = clean_profile(rng, customer_id, "Avery Hindsight", f"sample-wd-h{n:02d}", NOW)
        requested = profile.now  # When the wallet sent it.
        profile.finalize()
        before = snapshot(profile)
        if trap == "late_chargeback":
            # Sent once, already charged back, with the date it happened: the deposit can only
            # have been settled before that.
            deposit = profile.funding_deposit()
            deposit["status"] = "charged_back"
            deposit["status_since"] = requested + 21 * DAY
            out.append((profile, trap, [snapshot(profile)]))
            continue
        if trap == "closed_later":
            profile.customer["account_status"] = "closed_for_fraud"
            after = snapshot(profile) | {"account_status_since": (requested + 9 * DAY).isoformat()}
        else:
            profile.alerts.append(
                {
                    "id": f"{customer_id}-alert-late",
                    "customer_id": customer_id,
                    "kind": "chargeback_ratio",
                    "status": "open",
                    "created_at": requested + 2 * DAY,
                }
            )
            after = snapshot(profile)
        out.append((profile, trap, [before, after]))
    return out


def main() -> None:
    from synthetic.world import plan_batch

    rng = random.Random(SEED)
    plan = plan_batch(SEED, NOW, size=48, batch="sample")
    rows = payout_rows(plan, rng)
    # Each customer is a list of snapshots, applied in order.
    customers: dict[str, Any] = {p.id: [snapshot(p)] for p in plan.customers}
    for profile, trap, snapshots in hindsight_customers(rng):
        customers[profile.id] = snapshots
        w = profile.withdrawal
        rows.append(
            PayoutRow(
                w.reference,
                profile.id,
                w.payout_method_id,
                w.amount_cents,
                profile.now.isoformat(),
                APPROVE,
                APPROVE,
                "reviewer-2",
                f"hindsight trap: {trap}",
            )
        )
    # Most payouts are clean, as in a real month: spread over October, a few of them held
    # anyway by a cautious reviewer.
    for n in range(1, CLEAN_EXTRAS + 1):
        moment = NOW - rng.randint(1, 30) * DAY
        name = f"{rng.choice(FIRST_NAMES)} {rng.choice(LAST_NAMES)}"
        profile = clean_profile(rng, f"sample-k{n:03d}", name, f"sample-wd-k{n:03d}", moment)
        profile.finalize()
        customers[profile.id] = [snapshot(profile)]
        w = profile.withdrawal
        decision = HOLD if rng.random() < 0.08 else APPROVE
        rows.append(
            PayoutRow(
                w.reference,
                profile.id,
                w.payout_method_id,
                w.amount_cents,
                profile.now.astimezone(CENTRAL).isoformat(),
                decision,
                APPROVE,
                rng.choice(["reviewer-1", "reviewer-2", "reviewer-3"]),
            )
        )
    first = rows[0]
    extra_lines = [
        # A customer the operator never sent: reported, never scored as clean.
        ["sample-wd-x01", "sample-unknown", "sample-unknown-card-1", "$250.00",
         first.requested_at, "Cleared", "reviewer-1", "no customer data"],
        # The same withdrawal twice: scored once.
        [first.withdrawal_id, first.customer_id, first.payout_method_id,
         money(first.amount_cents), first.requested_at, WORDS[first.decision],
         first.reviewer, "exported twice"],
        # Bad rows: reported with row and column, while the good rows are still scored.
        ["sample-wd-x02", first.customer_id, first.payout_method_id, "12.345",
         first.requested_at, "Cleared", "reviewer-3", "three decimals"],
        ["sample-wd-x03", first.customer_id, first.payout_method_id, "$80.00",
         "", "Cleared", "reviewer-3", "no date"],
    ]  # fmt: skip

    recon = plan_reconciliation(rng, plan.customers, "sample")
    declines, tracker = recon.files()
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / "customers.json").write_text(json.dumps(customers, indent=1, sort_keys=True) + "\n")
    (OUT / "payouts.csv").write_bytes(render_payouts(rows, extra_lines))
    (OUT / "declines.csv").write_bytes(declines)
    (OUT / "tracker.csv").write_bytes(tracker)
    agreed_approvals = sum(1 for r in rows if r.expected == APPROVE and r.decision == APPROVE)
    expected = {
        "now": NOW.isoformat(),
        "payout_options": PAYOUT_OPTIONS,
        "reconciliation_options": RECONCILIATION_OPTIONS,
        "recommendations": {r.withdrawal_id: r.expected for r in rows},
        "payouts": {
            "rows_in_file": len(rows) + len(extra_lines),
            "scored": len(rows),
            "agreed": sum(1 for r in rows if r.expected == r.decision),
            "not_scored": 1,
            "bad_rows": 2,
            "duplicates": 1,
            "hours_saved": hours(agreed_approvals, PAYOUT_OPTIONS["minutes_per_case"]),
        },
        "reconciliation": recon.expected,
    }
    (OUT / "expected.json").write_text(json.dumps(expected, indent=1, sort_keys=True) + "\n")
    print(f"Wrote {len(customers)} customers and {len(rows)} payouts to {OUT}")


if __name__ == "__main__":
    main()
