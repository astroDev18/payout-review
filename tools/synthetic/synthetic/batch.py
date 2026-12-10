"""Generates one random batch, sends it through the API, and scores it.

    uv run python -m synthetic.batch [--seed N] [--size N] [--strict]

Each run is a new random batch; the seed is printed so a failure can be replayed exactly.
Exits 1 on any false approval, and with --strict on any other mismatch with the labels.
"""

import argparse
import json
import random
import sys
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from synthetic.alerts import plan_enrichment, print_enrichment, run_enrichment
from synthetic.api import Client
from synthetic.backtest import (
    payout_rows,
    plan_reconciliation,
    run_payout_backtest,
    run_reconciliation,
)
from synthetic.evaluate import (
    build_report,
    demo_activity,
    pick_guide,
    print_report,
    score,
    send_processor_events,
    shadow,
    submit,
)
from synthetic.families import print_families, run_families
from synthetic.settings import Settings, staff_roles
from synthetic.world import plan_batch, write_batch


def run_batch(settings: Settings, seed: int, size: int | None, activity: bool) -> dict[str, Any]:
    """The whole loop: plan, send upstream data and withdrawals through the API, score."""
    plan = plan_batch(seed, datetime.now(UTC), size)
    client = Client(
        settings.api_url, settings.token_secret, settings.provider_secret, staff_roles()
    )
    write_batch(client, plan)
    ids = submit(client, plan)
    send_processor_events(client, plan)
    scored = score(client, plan, ids)
    guide = pick_guide(plan, ids, random.Random(seed))
    report = build_report(plan, scored, shadow(client, scored), guide)
    # The CSV backtests on the same batch: each payout judged as of its request time, and a
    # family E decline report whose counts are known.
    rng = random.Random(seed)
    report["backtest"] = run_payout_backtest(client, payout_rows(plan, rng))
    report["reconciliation"] = run_reconciliation(
        client, plan_reconciliation(rng, plan.customers, plan.batch)
    )
    # Family C: alert enrichment on customers whose shared addresses and names are known.
    report["enrichment"] = run_enrichment(client, plan_enrichment(random.Random(seed), plan.batch))
    # Families A and D, documents and trade reviews, and the run-wide account action check.
    report["families"] = run_families(client, seed, plan.batch)
    if activity:
        demo_activity(client, plan, ids, guide)
    return report


def main() -> int:
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    parser.add_argument("--seed", type=int, help="replay a batch exactly; random by default")
    parser.add_argument(
        "--size", type=int, help="withdrawals in the batch; 30-60 at random by default"
    )
    parser.add_argument(
        "--strict", action="store_true", help="fail on any mismatch, not only false approvals"
    )
    parser.add_argument("--json", metavar="PATH", help="also write the full report as JSON")
    parser.add_argument("--batches", type=int, default=1, help="run this many fresh random batches")
    args = parser.parse_args()

    failures = 0
    for n in range(args.batches):
        seed = args.seed if args.seed is not None else random.SystemRandom().randrange(2**31)
        if args.batches > 1:
            print(f"\n===== Batch {n + 1} of {args.batches} (seed {seed}) =====")
        failures += one_batch(args, seed)
    if args.batches > 1:
        print(f"\n{args.batches - failures} of {args.batches} batches passed.")
    return 1 if failures else 0


def one_batch(args: argparse.Namespace, seed: int) -> int:
    report = run_batch(Settings.from_env(), seed, args.size, activity=False)
    print_report(report)
    if args.json:
        Path(args.json).write_text(json.dumps(report, indent=2))

    summary = report["summary"]
    backtest, recon = report["backtest"], report["reconciliation"]
    print(
        f"\nBacktest: {backtest['rows'] - len(backtest['mismatches'])}/{backtest['rows']}"
        " rows as labelled"
    )
    for mismatch in backtest["mismatches"]:
        print(f"  BACKTEST MISMATCH {mismatch}")
    print(f"Reconciliation (family E): {'exact' if recon['exact'] else 'DIFFERS'} {recon['got']}")
    enrichment = report["enrichment"]
    print_enrichment(enrichment)
    families = report["families"]
    print_families(families)
    baseline = summary["withdrawals"]
    added = len(enrichment["scenarios"]) + sum(len(f["scenarios"]) for f in families["families"])
    print(f"\nScenarios: {baseline} baseline withdrawals, {added} new-family scenarios.")
    # Every failure is listed, not just the first, so a run shows each family that caught it.
    failures = []
    if summary["false_approvals"] or backtest["false_approvals"]:
        total = summary["false_approvals"] + backtest["false_approvals"]
        failures.append(f"{total} false approval(s)")
    # A fact shown as "no" when it can't be computed is as wrong as a false approval.
    if not enrichment["passed"]:
        failures.append("family C enrichment differs from the manifest")
    failures += [f"{f['family']} failed" for f in families["families"] if not f["passed"]]
    if families["actions_without_approval"]:
        failures.append("account actions applied without approval")
    if args.strict and (
        summary["exact_matches"] != summary["withdrawals"]
        or backtest["mismatches"]
        or not recon["exact"]
    ):
        failures.append("labels not all matched (--strict)")
    for failure in failures:
        print(f"FAIL: {failure}")
    if failures:
        print(f"\nReplay with --seed {seed}.")
        return 1
    print("\nPASS: zero false approvals.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
