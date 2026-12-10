"""The CSV backtests, as an operator would run them: their past payouts with the reviewer's
decision, and (family E) a processor decline report against their chargeback tracker.

Both files are rendered from a plan whose ground truth is known, so the report must match it
exactly: each payout's recommendation equals its label, and the reconciliation counts and hours
equal the counts planted.
"""

import csv
import io
import json
import random
from dataclasses import dataclass, field
from datetime import timedelta, timezone
from typing import Any

from synthetic.api import Client
from synthetic.profile import Profile
from synthetic.scenarios import APPROVE, HOLD, REJECT
from synthetic.world import Plan

# How a typical export words its decisions; the mapping step translates them.
WORDS = {APPROVE: "Cleared", HOLD: "Held", REJECT: "Declined"}
DECISIONS = {"Cleared": APPROVE, "Held": HOLD, "Declined": REJECT}
CENTRAL = timezone(timedelta(hours=-5), "CDT")
PAYOUT_OPTIONS: dict[str, Any] = {
    "columns": {
        "withdrawal_id": "withdrawal_id",
        "customer_id": "customer_id",
        "payout_method_id": "payout_method_id",
        "amount": "amount",
        "requested_at": "requested_at",
        "decision": "decision",
        "reviewer": "reviewer",
        "note": "note",
    },
    "decisions": DECISIONS,
    "amount_unit": "dollars",
    "date_format": "rfc3339",
    "minutes_per_case": 6,
}
TRACKER_STATUSES = {
    "Open": "open",
    "In review": "open",
    "Closed - won": "resolved",
    "Recovered": "resolved",
}
MINUTES_PER_ROW = 4


def money(cents: int) -> str:
    """$1,234.50, the way spreadsheets export it."""
    return f"${cents // 100:,}.{cents % 100:02d}"


@dataclass(frozen=True)
class PayoutRow:
    withdrawal_id: str
    customer_id: str
    payout_method_id: str
    amount_cents: int
    requested_at: str
    decision: str
    expected: str  # What the product must recommend, as of the request time.
    reviewer: str = ""
    note: str = ""


def payout_rows(plan: Plan, rng: random.Random) -> list[PayoutRow]:
    rows = []
    for planted in plan.planted:
        w = planted.profile.withdrawal
        rows.append(
            PayoutRow(
                withdrawal_id=w.reference,
                customer_id=planted.profile.id,
                payout_method_id=w.payout_method_id,
                amount_cents=w.amount_cents,
                # When the wallet asked the service, which is the time the checks judge, as live.
                requested_at=planted.profile.now.astimezone(CENTRAL).isoformat(),
                decision=planted.scenario.human,
                # Processor events arrive after the request: judged as of then, the payout was
                # clean, and a later chargeback must not leak backwards into the backtest.
                expected=APPROVE if planted.scenario.events else planted.scenario.expected,
                reviewer=rng.choice(["reviewer-1", "reviewer-2", "reviewer-3"]),
            )
        )
    return rows


def render_payouts(rows: list[PayoutRow], extra: list[list[str]] | None = None) -> bytes:
    out = io.StringIO()
    writer = csv.writer(out, lineterminator="\n")
    writer.writerow(list(PAYOUT_OPTIONS["columns"]))
    for r in rows:
        writer.writerow(
            [
                r.withdrawal_id,
                r.customer_id,
                r.payout_method_id,
                money(r.amount_cents),
                r.requested_at,
                WORDS[r.decision],
                r.reviewer,
                r.note,
            ]
        )
    for line in extra or []:
        writer.writerow(line)
    return out.getvalue().encode()


@dataclass
class Reconciliation:
    """Family E: a decline report and a tracker with known counts."""

    declines: list[list[str]] = field(default_factory=list)
    tracker: list[list[str]] = field(default_factory=list)
    expected: dict[str, Any] = field(default_factory=dict)

    def files(self) -> tuple[bytes, bytes]:
        def render(header: list[str], rows: list[list[str]]) -> bytes:
            out = io.StringIO()
            writer = csv.writer(out, lineterminator="\n")
            writer.writerow(header)
            writer.writerows(rows)
            return out.getvalue().encode()

        return (
            render(
                ["merchant_reference", "customer_id", "amount", "decline_reason"], self.declines
            ),
            render(["reference", "status", "note"], self.tracker),
        )


RECONCILIATION_OPTIONS: dict[str, Any] = {
    "decline_columns": {
        "reference": "merchant_reference",
        "amount": "amount",
        "customer_id": "customer_id",
        "reason": "decline_reason",
    },
    "tracker_columns": {"reference": "reference", "status": "status", "note": "note"},
    "statuses": TRACKER_STATUSES,
    "amount_unit": "dollars",
    "minutes_per_row": MINUTES_PER_ROW,
}


def plan_reconciliation(
    rng: random.Random, customers: list[Profile], prefix: str
) -> Reconciliation:
    """Pick real deposits to be declined, some already resolved in the tracker, plus rows that
    can't match (unknown reference, wrong amount) and tracker rows with no decline."""
    deposits = [(p, d) for p in customers for d in p.deposits]
    rng.shuffle(deposits)
    matched_n = min(len(deposits) // 2, rng.randint(8, 20))
    resolved_n = min(len(deposits) - matched_n - 2, rng.randint(2, 6))
    wrong_amount_n = 2
    picks = deposits[: matched_n + resolved_n + wrong_amount_n]
    recon = Reconciliation()
    reasons = ["R01 insufficient funds", "R02 account closed", "10.4 fraud", "13.1 not received"]
    for i, (profile, deposit) in enumerate(picks):
        amount = int(deposit["amount_cents"])
        if i >= matched_n + resolved_n:
            amount += 100  # The processor's amount differs from the deposit on file.
        recon.declines.append([deposit["id"], profile.id, money(amount), rng.choice(reasons)])
        if matched_n <= i < matched_n + resolved_n:
            recon.tracker.append([deposit["id"], rng.choice(["Closed - won", "Recovered"]), ""])
        elif i < matched_n and rng.random() < 0.3:
            recon.tracker.append([deposit["id"], rng.choice(["Open", "In review"]), "chasing"])
    unknown_n = rng.randint(1, 4)
    for n in range(unknown_n):
        recon.declines.append(
            [
                f"{prefix}-ext-{n + 1}",
                "",
                money(rng.randint(10, 500) * 100),
                "R01 insufficient funds",
            ]
        )
    tracker_only_n = rng.randint(1, 4)
    for n in range(tracker_only_n):
        recon.tracker.append(
            [f"{prefix}-old-{n + 1}", rng.choice(["Open", "Recovered"]), "from last month"]
        )
    # One decline sent twice: it must be counted once.
    recon.declines.append(list(recon.declines[0]))
    rng.shuffle(recon.declines)
    rng.shuffle(recon.tracker)
    recon.expected = {
        "matched": matched_n,
        "already_resolved": resolved_n,
        "unmatched": unknown_n + wrong_amount_n,
        "tracker_only": tracker_only_n,
        "hours_saved": hours(matched_n, MINUTES_PER_ROW),
    }
    return recon


def hours(cases: int, minutes: float) -> str:
    """Cases x minutes / 60 to one decimal place, rounded half up, as the report prints it."""
    tenths = int(cases * minutes / 6 + 0.5)
    return f"{tenths // 10}.{tenths % 10}"


def run_payout_backtest(client: Client, rows: list[PayoutRow]) -> dict[str, Any]:
    """Upload the payouts and compare each row's recommendation to its label."""
    files = {
        "file": ("payouts.csv", render_payouts(rows)),
        "options": ("options.json", json.dumps(PAYOUT_OPTIONS).encode()),
    }
    response = client.upload("ops-admin", "/ops/backtests?format=csv", files)
    if response.status != 200:
        raise RuntimeError(f"backtest failed: {response.status} {response.body}")
    by_id = {r.withdrawal_id: r for r in rows}
    mismatches = []
    false_approvals = 0
    for line in csv.DictReader(io.StringIO(response.body)):
        row = by_id.get(line["withdrawal_id"])
        if row is None or line["product_recommendation"] == row.expected:
            continue
        if line["product_recommendation"] == APPROVE:
            false_approvals += 1
        mismatches.append(
            f"{row.withdrawal_id}: expected {row.expected}, got "
            f"{line['product_recommendation'] or line['comparison']} ({line['reasons']})"
        )
    return {"rows": len(rows), "mismatches": mismatches, "false_approvals": false_approvals}


def run_reconciliation(client: Client, recon: Reconciliation) -> dict[str, Any]:
    declines, tracker = recon.files()
    files = {
        "declines": ("declines.csv", declines),
        "tracker": ("tracker.csv", tracker),
        "options": ("options.json", json.dumps(RECONCILIATION_OPTIONS).encode()),
    }
    response = client.upload("ops-admin", "/ops/backtests/reconciliation", files)
    if response.status != 200:
        raise RuntimeError(f"reconciliation backtest failed: {response.status} {response.body}")
    got = {key: response.body[key] for key in recon.expected}
    return {"expected": recon.expected, "got": got, "exact": got == recon.expected}
