"""Runs one batch through the service and scores it against the planted ground truth.

A false approval is an "approve" on a withdrawal whose label says hold or reject. The service
never sees a label: it gets withdrawals through its public API, like any operator's would be.
"""

import random
import uuid
from collections import Counter
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from typing import Any

from synthetic.api import Client
from synthetic.scenarios import APPROVE, HOLD, REJECT
from synthetic.world import Plan, Planted

OUTCOMES = (APPROVE, HOLD, REJECT)
# A fixed namespace, so a re-submitted withdrawal reuses its idempotency key.
IDEMPOTENCY_NAMESPACE = uuid.UUID("6f1c2a7e-5d0b-4c3e-9a8f-2b7d1e4c6a90")
# Hard-stop scenarios the guided demo may open.
GUIDE_HARD_STOPS = (
    "kyc_pending",
    "deposit_charged_back",
    "balance_off_by_a_cent",
    "account_suspended",
)


@dataclass(frozen=True)
class Scored:
    planted: Planted
    withdrawal_id: str
    withdrawal: dict[str, Any]
    outcome: str
    reasons: frozenset[str]
    sar: bool

    @property
    def false_approval(self) -> bool:
        return self.outcome == APPROVE and self.planted.scenario.expected != APPROVE

    @property
    def problems(self) -> list[str]:
        scenario = self.planted.scenario
        found = []
        if self.outcome != scenario.expected:
            found.append(f"recommended {self.outcome}, expected {scenario.expected}")
        if missing := scenario.reasons - self.reasons:
            found.append(f"missing reasons {sorted(missing)}")
        if extra := self.reasons - scenario.reasons:
            found.append(f"unexpected reasons {sorted(extra)}")
        if self.sar != scenario.sar:
            found.append(f"SAR flag {self.sar}, expected {scenario.sar}")
        return found


def submit(client: Client, plan: Plan) -> dict[str, str]:
    """Submit each planted withdrawal as the operator's wallet; returns reference -> our ID."""
    ids: dict[str, str] = {}
    for planted in plan.planted:
        w = planted.profile.withdrawal
        body = {
            "external_reference": w.reference,
            "customer_id": planted.profile.id,
            "payout_method_id": w.payout_method_id,
            "amount_cents": w.amount_cents,
            "currency": "USD",
            "customer_requested_at": w.customer_requested_at.isoformat(),
        }
        key = str(uuid.uuid5(IDEMPOTENCY_NAMESPACE, w.reference))
        headers = {"Idempotency-Key": key}
        response = client.call("platform-wallet", "POST", "/withdrawals", body, headers)
        if response.status not in (200, 201):
            raise RuntimeError(f"submit {w.reference} failed: {response.status} {response.body}")
        ids[w.reference] = str(response.body["id"])
    return ids


# Words a real processor might start sending without notice. Each batch picks one nobody has
# mapped yet, so a word ops published in a demo never turns an expected hold into an approval.
UNKNOWN_WORDS = (
    "RISK_HOLD",
    "UNDER_REVIEW",
    "COMPLIANCE_HOLD",
    "PENDING_VERIFICATION",
    "ON_HOLD",
    "MANUAL_REVIEW",
    "FUNDS_FROZEN",
    "AWAITING_DOCS",
    "BANK_REVIEW",
    "SUSPENDED",
)


def unknown_word(client: Client, plan: Plan) -> str:
    """A word from UNKNOWN_WORDS the simulator has no meaning for, chosen by the batch's seed;
    the batch-suffixed fallback once ops have mapped them all."""
    adapters = client.call("ops-admin", "GET", "/processors").body["adapters"]
    simulator = next(a for a in adapters if a["name"] == "simulator")
    mapped = {
        word.lower() for words in simulator["status_map"]["statuses"].values() for word in words
    }
    free = [w for w in UNKNOWN_WORDS if w.lower() not in mapped]
    if not free:
        return f"HELD_{plan.batch.upper()}"
    return random.Random(plan.batch).choice(free)


def send_processor_events(client: Client, plan: Plan) -> int:
    """Play the simulator processor for each scenario with events: each event re-checks the
    customer's open withdrawal in the same transaction, so scoring afterwards sees the result."""
    sent = 0
    needs_word = any("{unknown}" in e for p in plan.planted for e in p.scenario.events)
    unknown = unknown_word(client, plan) if needs_word else ""
    for planted in plan.planted:
        deposit = planted.profile.funding_deposit()
        for n, event in enumerate(planted.scenario.events, start=1):
            word, _, option = event.replace("{unknown}", unknown).partition(":")
            full = int(deposit["amount_cents"])
            amount = full // 4 if option == "partial" else full
            body = {
                "id": f"{planted.reference}-evt-{n}",
                "kind": "deposit",
                # One dispute per deposit: its opening and its reversal share the item ID.
                "item_id": f"{deposit['id']}-dispute",
                "reference": deposit["id"],
                "status": word,
                "amount": f"{amount // 100}.{amount % 100:02d}",
                "reason_code": "R10",
                "occurred_at": datetime.now(UTC).isoformat(),
            }
            response = client.processor_event("simulator", "Simulator-Signature", body)
            if response.status != 200:
                problem = f"{response.status} {response.body}"
                raise RuntimeError(f"processor event {body['id']}: {problem}")
            sent += 1
    return sent


def score(client: Client, plan: Plan, ids: dict[str, str]) -> list[Scored]:
    scored = []
    for planted in plan.planted:
        withdrawal_id = ids[planted.reference]
        withdrawal = client.call("ops-admin", "GET", f"/ops/withdrawals/{withdrawal_id}").body
        recommendation = withdrawal["recommendation"]
        checks = recommendation["checks"]
        reasons = frozenset(r["code"] for check in checks for r in check["reasons"])
        sar = bool(recommendation["sar_reasons"])
        outcome = recommendation["outcome"]
        scored.append(Scored(planted, withdrawal_id, withdrawal, outcome, reasons, sar))
    return scored


def shadow(client: Client, scored: list[Scored]) -> dict[str, Any]:
    """Score the same withdrawals as history, against what humans decided under the old tools."""
    items = [
        {
            "external_reference": s.planted.reference,
            "customer_id": s.withdrawal["customer_id"],
            "payout_method_id": s.withdrawal["payout_method_id"],
            "amount_cents": s.withdrawal["amount_cents"],
            "requested_at": s.withdrawal["requested_at"],
            "human_decision": s.planted.scenario.human,
        }
        for s in scored
    ]
    response = client.call("ops-admin", "POST", "/ops/shadow-runs", {"items": items})
    if response.status != 200:
        raise RuntimeError(f"shadow run failed: {response.status} {response.body}")
    return dict(response.body)


def pick_guide(plan: Plan, ids: dict[str, str], rng: random.Random) -> dict[str, str]:
    """One hard-stop case and one clean case for the console's guided demo."""
    hard = [p for p in plan.planted if p.scenario.name in GUIDE_HARD_STOPS]
    clean = [p for p in plan.planted if p.scenario.name == "clean"]
    return {
        "hard_stop": ids[rng.choice(hard).reference],
        "clean": ids[rng.choice(clean).reference],
    }


def demo_activity(client: Client, plan: Plan, ids: dict[str, str], guide: dict[str, str]) -> None:
    """A little life in the queue: some approved and reported by the provider, some claimed."""
    spare = [p for p in plan.planted if ids[p.reference] not in guide.values()]
    approvable = [p for p in spare if p.scenario.expected == APPROVE][:3]
    provider_reports: list[list[str]] = [["received", "paid"], ["received", "failed"], []]
    for planted, statuses in zip(approvable, provider_reports, strict=False):
        withdrawal_id = ids[planted.reference]
        base = f"/reviewer/withdrawals/{withdrawal_id}"
        client.call("reviewer-1", "POST", f"{base}/claim")
        investigation = client.call("reviewer-1", "GET", base).body
        decision = {
            "outcome": "approve",
            "recommendation_id": investigation["recommendation"]["id"],
        }
        client.call("reviewer-1", "POST", f"{base}/decision", decision)
        for status in statuses:
            client.provider_callback(
                {
                    "event_id": f"demo-{withdrawal_id}-{status}",
                    "withdrawal_id": withdrawal_id,
                    "status": status,
                    "failure_code": "account_closed" if status == "failed" else None,
                    "occurred_at": datetime.now(UTC).isoformat(),
                }
            )
    for planted in [p for p in spare if p.scenario.expected != APPROVE][:2]:
        client.call("reviewer-2", "POST", f"/reviewer/withdrawals/{ids[planted.reference]}/claim")


def build_report(
    plan: Plan, scored: list[Scored], shadow_report: dict[str, Any], guide: dict[str, str]
) -> dict[str, Any]:
    counts = Counter((s.planted.scenario.expected, s.outcome) for s in scored)
    sar_expected = [s for s in scored if s.planted.scenario.sar]
    return {
        "batch": plan.batch,
        "seed": plan.seed,
        "generated_at": datetime.now(UTC).isoformat(),
        "guide": guide,
        "summary": {
            "withdrawals": len(scored),
            "scenarios": len({s.planted.scenario.name for s in scored}),
            "false_approvals": sum(s.false_approval for s in scored),
            "recommendation_matches": sum(s.outcome == s.planted.scenario.expected for s in scored),
            "exact_matches": sum(not s.problems for s in scored),
            "sar_expected": len(sar_expected),
            "sar_flagged": sum(s.sar for s in sar_expected),
        },
        "confusion": {e: {a: counts[(e, a)] for a in OUTCOMES} for e in OUTCOMES},
        "withdrawals": [
            {
                "id": s.withdrawal_id,
                "external_reference": s.planted.reference,
                "scenario": s.planted.scenario.name,
                "expected": s.planted.scenario.expected,
                "recommendation": s.outcome,
                "expected_reasons": sorted(s.planted.scenario.reasons),
                "reasons": sorted(s.reasons),
                "sar_expected": s.planted.scenario.sar,
                "sar": s.sar,
                "human_decision": s.planted.scenario.human,
                "problems": s.problems,
            }
            for s in scored
        ],
        "shadow": shadow_report,
    }


def print_report(report: dict[str, Any]) -> None:
    s = report["summary"]
    print(f"Batch {report['batch']} (seed {report['seed']}): {s['withdrawals']} withdrawals")
    print("\nConfusion matrix (rows: ground truth, columns: recommendation)")
    print(f"{'':>10}" + "".join(f"{o:>10}" for o in OUTCOMES))
    for expected in OUTCOMES:
        row = report["confusion"][expected]
        print(f"{expected:>10}" + "".join(f"{row[actual]:>10}" for actual in OUTCOMES))
    print(f"\nFalse approvals:             {s['false_approvals']}")
    print(f"Recommendation matches:      {s['recommendation_matches']}/{s['withdrawals']}")
    print(f"Exact (outcome+reasons+SAR): {s['exact_matches']}/{s['withdrawals']}")
    print(f"SAR candidates flagged:      {s['sar_flagged']}/{s['sar_expected']}")
    for w in report["withdrawals"]:
        for problem in w["problems"]:
            print(f"  MISMATCH {w['external_reference']} [{w['scenario']}]: {problem}")
    sh = report["shadow"]
    print(f"\nShadow mode: agreed with planted human decisions {sh['agreed']}/{sh['scored']}")
    print(f"Service stricter: {sh['service_stricter']}   Service looser: {sh['service_looser']}")


# Before each demo batch, the demo's own reviewer closes what earlier batches left open, so the
# queue shows a realistic mix of waits rather than days of backlog. Through the API, as a person
# would: clean withdrawals the checks would approve are approved, the rest rejected with a note.
TIDY_REVIEWER = "reviewer-3"
TIDY_AFTER = timedelta(hours=6)
TIDY_LIMIT = 150  # Per batch, so a load stays well inside the console's timeout.
TIDY_NOTE = (
    "Closed by the demo's housekeeping before a new batch: synthetic data, no real customer."
)


def tidy_queue(client: Client) -> dict[str, int]:
    cutoff = datetime.now(UTC) - TIDY_AFTER
    closed = {"approved": 0, "rejected": 0, "alerts": 0}
    queued = client.call("ops-admin", "GET", "/ops/withdrawals?status=queued&limit=100").body or []
    old = [w for w in queued if datetime.fromisoformat(w["requested_at"]) < cutoff]
    for w in old[:TIDY_LIMIT]:
        base = f"/reviewer/withdrawals/{w['id']}"
        if client.call(TIDY_REVIEWER, "POST", f"{base}/claim").status != 200:
            continue  # Someone else took it meanwhile.
        investigation = client.call(TIDY_REVIEWER, "GET", base).body
        rec = investigation["recommendation"]
        approve = rec["outcome"] == "approve"
        decision = {"outcome": "approve" if approve else "reject", "recommendation_id": rec["id"]}
        if not approve:
            decision["note"] = TIDY_NOTE
        if client.call(TIDY_REVIEWER, "POST", f"{base}/decision", decision).status == 200:
            closed["approved" if approve else "rejected"] += 1
    alerts = client.call("ops-admin", "GET", "/alerts").body or {}
    for item in (alerts.get("items") or [])[: max(0, TIDY_LIMIT - len(old))]:
        if item["status"] != "open" or datetime.fromisoformat(item["opened_at"]) >= cutoff:
            continue
        if client.call(TIDY_REVIEWER, "POST", f"/cases/{item['id']}/claim").status != 200:
            continue
        resolved = client.call(
            TIDY_REVIEWER,
            "POST",
            f"/cases/{item['id']}/resolve",
            {"outcome": "dismissed", "note": TIDY_NOTE},
        )
        closed["alerts"] += resolved.status == 200
    return closed
