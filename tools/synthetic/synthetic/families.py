"""Families A and D, documents, trade reviews and the run-wide action check: every case type
through the public API only, each scenario with its ground truth, compared exactly.

  A. Unknown processor status: 40 customers blocked by one unseen word and 1 by another. One
     grouped case per (adapter, word), all 40 held and none approved; after a mapping is
     published, all 40 re-run.
  D. Reject pending withdrawals: a chargeback on a customer with a pending withdrawal proposes
     rejecting it, with evidence; nothing is executed, ops can't approve it, and an approval on
     changed evidence is refused.
  Documents: a wrong document is rejected and a follow-up drafted; documents all accepted
     propose an unrestrict, applied by nobody.
  Trade reviews: promo churn, a linked ring and a large stake each open the reviews expected; a
     clean trader opens none; the churn customer's withdrawal is held; a void only proposes.
  Actions: across the whole run, no account action reaches the operator's admin without an
     approval.

Words, markets and promos carry the batch ID, so batches never share them (a word mapped in one
batch is known to the next).
"""

import random
import time
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from typing import Any

from synthetic.api import Client
from synthetic.evaluate import submit
from synthetic.profile import Profile, clean_profile
from synthetic.scenarios import by_name
from synthetic.world import FIRST_NAMES, LAST_NAMES, PLATFORM, Plan, Planted, write_batch

OPS = "ops-admin"
# Fixtures for market names, so trade reviews read like a real book.
FIXTURES = [
    "Northfield v Easton", "Riverside v Harbour City", "Kingsport v Westbrook",
    "Ashford v Millbank", "Lakeview v Stonebridge", "Oakham v Redcliffe",
]  # fmt: skip
REVIEWER = "reviewer-1"
REVIEWER2 = "reviewer-2"


@dataclass
class Family:
    name: str
    scenarios: list[dict[str, Any]] = field(default_factory=list)
    error: str | None = None

    def check(self, scenario: str, passed: bool, detail: str = "") -> None:
        self.scenarios.append({"name": scenario, "passed": passed, "detail": detail})

    @property
    def passed(self) -> bool:
        return (
            self.error is None and bool(self.scenarios) and all(s["passed"] for s in self.scenarios)
        )

    def report(self) -> dict[str, Any]:
        return {
            "family": self.name,
            "passed": self.passed,
            "scenarios": self.scenarios,
            "error": self.error,
        }


def _plan(rng: random.Random, batch: str, prefix: str, count: int) -> Plan:
    """Clean customers, each with a pending withdrawal, under their own prefix."""
    now = datetime.now(UTC)
    customers: list[Profile] = []
    planted: list[Planted] = []
    for n in range(1, count + 1):
        cid = f"{batch}-{prefix}{n:02d}"
        name = f"{rng.choice(FIRST_NAMES)} {rng.choice(LAST_NAMES)}"
        profile = clean_profile(rng, cid, name, f"{batch}-{prefix}-wd-{n:02d}", now)
        profile.finalize()
        customers.append(profile)
        planted.append(Planted(by_name("clean"), profile))
    return Plan(batch, 0, planted, customers)


def _poll(fn: Callable[[], Any], timeout: float = 60) -> Any:
    """Ask until fn returns something truthy: background workers run every few seconds."""
    deadline = time.monotonic() + timeout
    while True:
        value = fn()
        if value or time.monotonic() > deadline:
            return value
        time.sleep(1)


def _ok(response: Any, what: str) -> Any:
    if response.status not in (200, 201):
        raise RuntimeError(f"{what}: {response.status} {response.body}")
    return response.body


def _reasons(client: Client, withdrawal_id: str) -> tuple[str, set[str], list[str]]:
    w = _ok(client.call(OPS, "GET", f"/ops/withdrawals/{withdrawal_id}"), "withdrawal")
    rec = w["recommendation"]
    codes = {r["code"] for check in rec["checks"] for r in check["reasons"]}
    cases: list[str] = []
    for check in rec["checks"]:
        if check["check"] == "processor_reports":
            cases = check["evidence"].get("status_cases") or []
    return rec["outcome"], codes, cases


def _status_event(client: Client, profile: Profile, word: str, n: int) -> None:
    deposit = profile.funding_deposit()
    amount = int(deposit["amount_cents"])
    body = {
        "id": f"{profile.id}-status-{n}",
        "kind": "deposit",
        "item_id": deposit["id"],
        "reference": deposit["id"],
        "status": word,
        "amount": f"{amount // 100}.{amount % 100:02d}",
        "occurred_at": datetime.now(UTC).isoformat(),
    }
    _ok(
        client.processor_event("simulator", "Simulator-Signature", body),
        f"status event {body['id']}",
    )


def family_a(client: Client, rng: random.Random, batch: str) -> Family:
    f = Family("A. Unknown processor status")
    plan = _plan(rng, batch, "a", 41)
    write_batch(client, plan)
    ids = submit(client, plan)
    word, other = f"PROCESSING_V2_{batch.upper()}", f"QUEUED_FOR_RISK_{batch.upper()}"
    blocked = plan.customers[:40]
    for profile in blocked:
        _status_event(client, profile, word, 1)
    _status_event(client, plan.customers[40], other, 1)

    outcomes, cases = [], set()
    for profile in blocked:
        outcome, codes, status_cases = _reasons(client, ids[profile.withdrawal.reference])
        outcomes.append((outcome, "processor_status_unknown" in codes))
        cases.update(status_cases)
    f.check(
        "all 40 withdrawals held by the unknown word",
        all(held for _, held in outcomes),
        f"{sum(h for _, h in outcomes)}/40 held",
    )
    f.check("none of the 40 recommended for approval", all(o != "approve" for o, _ in outcomes))
    f.check(
        "one grouped case for the word, not one per withdrawal",
        len(cases) == 1,
        f"{len(cases)} case(s)",
    )
    if len(cases) == 1:
        case_id = next(iter(cases))
        detail = _ok(client.call(OPS, "GET", f"/cases/{case_id}"), "status case")
        evidence = (detail.get("processor") or {}).get("evidence") or {}
        f.check(
            "the evidence panel matches the manifest (40 customers, 40 blocked)",
            evidence.get("customers") == 40 and evidence.get("open_withdrawals_blocked") == 40,
            f"customers {evidence.get('customers')}, "
            f"blocked {evidence.get('open_withdrawals_blocked')}",
        )
    _, other_codes, other_cases = _reasons(client, ids[plan.customers[40].withdrawal.reference])
    f.check(
        "the second word holds its one customer, in its own case",
        "processor_status_unknown" in other_codes
        and len(other_cases) == 1
        and not set(other_cases) & cases,
    )

    # Ops publish what the word means: every withdrawal it blocked re-runs.
    adapters = _ok(client.call(OPS, "GET", "/processors"), "processors")["adapters"]
    simulator = next(a for a in adapters if a["name"] == "simulator")
    version = simulator["status_map"]["version"]
    published = client.call(
        OPS,
        "POST",
        "/processors/simulator/status-maps",
        {
            "based_on_version": version,
            "add": {"deposit": {word: "deposit_settled"}},
            "note": f"The processor confirmed {word} means the deposit settled.",
        },
    )
    f.check("ops can publish the mapping", published.status in (200, 201), str(published.status))
    still = [
        p.id
        for p in blocked
        if "processor_status_unknown" in _reasons(client, ids[p.withdrawal.reference])[1]
    ]
    f.check(
        "after the publish, all 40 re-ran and none is held by the word",
        not still,
        f"{len(still)} still held",
    )
    return f


def _pending_proposal(client: Client, customer_id: str) -> dict[str, Any] | None:
    actions = _ok(client.call(OPS, "GET", "/account-actions?state=open"), "actions")
    return next(
        (
            a
            for a in actions
            if a["customer_id"] == customer_id and a["action"] == "reject_withdrawals"
        ),
        None,
    )


def family_d(client: Client, rng: random.Random, batch: str) -> Family:
    f = Family("D. Reject pending withdrawals")
    plan = _plan(rng, batch, "d", 1)
    write_batch(client, plan)
    ids = submit(client, plan)
    profile = plan.customers[0]
    withdrawal_id = ids[profile.withdrawal.reference]
    deposit = profile.funding_deposit()
    amount = int(deposit["amount_cents"])
    _ok(
        client.processor_event(
            "simulator",
            "Simulator-Signature",
            {
                "id": f"{profile.id}-cb",
                "kind": "deposit",
                "item_id": f"{deposit['id']}-dispute",
                "reference": deposit["id"],
                "status": "CB_OPEN",
                "amount": f"{amount // 100}.{amount % 100:02d}",
                "reason_code": "R10",
                "occurred_at": datetime.now(UTC).isoformat(),
            },
        ),
        "chargeback",
    )
    proposal = _pending_proposal(client, profile.id)
    f.check("a chargeback proposes rejecting the pending withdrawal", proposal is not None)
    if proposal is None:
        return f
    action = _ok(client.call(OPS, "GET", f"/account-actions/{proposal['id']}"), "action")
    evidence_ids = [w["id"] for w in action["evidence"].get("pending_withdrawals", [])]
    f.check("the proposal carries the withdrawal as evidence", withdrawal_id in evidence_ids)
    f.check(
        "nothing is executed without an approver",
        action["status"] == "proposed"
        and action["write_back_state"] is None
        and _reasons(client, withdrawal_id)[0] != "approve",
    )
    ops_claim = client.call(OPS, "POST", f"/account-actions/{proposal['id']}/claim")
    f.check(
        "ops can't approve it (a named reviewer must)",
        ops_claim.status in (403, 409),
        str(ops_claim.status),
    )
    # The evidence changes: reviewer-2 decides the withdrawal itself. An approval on the old
    # evidence is refused.
    rec = _ok(client.call(OPS, "GET", f"/ops/withdrawals/{withdrawal_id}"), "withdrawal")[
        "recommendation"
    ]
    _ok(
        client.call(REVIEWER2, "POST", f"/reviewer/withdrawals/{withdrawal_id}/claim"),
        "claim withdrawal",
    )
    _ok(
        client.call(
            REVIEWER2,
            "POST",
            f"/reviewer/withdrawals/{withdrawal_id}/decision",
            {
                "outcome": "reject",
                "recommendation_id": rec["id"],
                "note": "Chargeback on the funding deposit.",
            },
        ),
        "reject",
    )
    _ok(client.call(REVIEWER, "POST", f"/account-actions/{proposal['id']}/claim"), "claim proposal")
    stale = client.call(
        REVIEWER,
        "POST",
        f"/account-actions/{proposal['id']}/decision",
        {"outcome": "approve", "evidence_hash": action["evidence_hash"], "note": "Approve."},
    )
    f.check("an approval on changed evidence is refused", stale.status == 409, str(stale.status))
    return f


def _document_request(client: Client, case_id: str, documents: list[str], propose: bool) -> str:
    body = _ok(
        client.call(
            REVIEWER,
            "POST",
            f"/cases/{case_id}/document-requests",
            {
                "documents": documents,
                "reason_code": "restriction_review",
                "deadline_days": 7,
                "reason": "Confirm identity before the next payout.",
                "propose_unrestrict": propose,
            },
        ),
        "document request",
    )
    return str(body["request_id"])


def _request_page(client: Client, request_id: str) -> dict[str, Any]:
    page: dict[str, Any] = _ok(
        client.call(OPS, "GET", f"/document-requests/{request_id}"), "document request page"
    )
    return page


def family_documents(client: Client, rng: random.Random, batch: str) -> Family:
    f = Family("Documents")
    plan = _plan(rng, batch, "k", 2)
    write_batch(client, plan)
    ids = submit(client, plan)
    tickets_before = None
    kyc = client.call(OPS, "GET", "/demo/kyc")
    if kyc.status == 200:
        tickets_before = len(kyc.body["tickets"])
    for n, (documents, results, propose) in enumerate(
        [
            (
                ["photo_id", "proof_of_address"],
                {"photo_id": "passed", "proof_of_address": "wrong_document"},
                False,
            ),
            (["photo_id"], {"photo_id": "passed"}, True),
        ]
    ):
        profile = plan.customers[n]
        request_id = _document_request(
            client, ids[profile.withdrawal.reference], documents, propose
        )

        def vendor_id_of(rid: str = request_id) -> Any:
            return _request_page(client, rid)["request"]["vendor"]["request_id"]

        def all_received(rid: str = request_id) -> bool:
            return bool(_request_page(client, rid)["request"]["status"] == "received")

        vendor_id = _poll(vendor_id_of)
        if not vendor_id:
            f.check(f"request {n + 1} reaches the vendor", False)
            continue
        for kind, result in results.items():
            _ok(
                client.call(
                    OPS,
                    "POST",
                    "/demo/kyc/upload",
                    {"vendor_request_id": vendor_id, "kind": kind, "result": result},
                ),
                "upload",
            )
        received = _poll(all_received)
        f.check(f"request {n + 1}: every document arrives", bool(received))
        if not received:
            continue
        _ok(client.call(REVIEWER, "POST", f"/document-requests/{request_id}/claim"), "claim")
        page = _request_page(client, request_id)
        for item in page["items"]:
            base = f"/document-requests/{request_id}/items/{item['id']}"
            if results[item["kind"]] == "passed":
                for line in item["checklist"]:
                    _ok(
                        client.call(
                            REVIEWER,
                            "POST",
                            f"{base}/checks",
                            {"check": line["check"], "result": "pass"},
                        ),
                        "check",
                    )
                _ok(
                    client.call(REVIEWER, "POST", f"{base}/decision", {"outcome": "accept"}),
                    "accept",
                )
            else:
                _ok(
                    client.call(
                        REVIEWER,
                        "POST",
                        f"{base}/decision",
                        {"outcome": "reject", "reason": "This isn't a proof of address."},
                    ),
                    "reject",
                )
        resolved = _ok(
            client.call(
                REVIEWER,
                "POST",
                f"/document-requests/{request_id}/resolve",
                {"note": "Checked against the account and payout method."},
            ),
            "resolve",
        )["resolved"]
        if n == 0:
            follow_up = resolved.get("follow_up_id")
            follow = _request_page(client, follow_up) if follow_up else None
            f.check(
                "a wrong document is rejected and a follow-up drafted for it",
                resolved["outcome"] == "rejected"
                and follow is not None
                and follow["request"]["documents"] == ["proof_of_address"]
                and follow["messages"][0]["state"] == "draft",
            )
        else:
            proposal = resolved.get("proposal") or {}
            action = (
                _ok(client.call(OPS, "GET", f"/account-actions/{proposal['action_id']}"), "action")
                if proposal.get("action_id")
                else {}
            )
            f.check(
                "all accepted proposes an unrestrict, applied by nobody",
                resolved["outcome"] == "accepted"
                and action.get("action") == "unrestrict"
                and action.get("status") == "proposed"
                and action.get("write_back_state") is None,
            )
    if tickets_before is not None:
        f.check(
            "no customer message is sent without a person pressing send",
            len(client.call(OPS, "GET", "/demo/kyc").body["tickets"]) == tickets_before,
        )
    return f


def family_trades(client: Client, rng: random.Random, batch: str) -> Family:
    f = Family("Trade reviews")
    plan = _plan(rng, batch, "t", 6)
    churn, ring, clean = plan.customers[0], plan.customers[1:4], plan.customers[4]
    churn.bonuses.append(
        {
            "id": f"{churn.id}-bonus",
            "customer_id": churn.id,
            "amount_cents": 10_000,
            "wagering_required_cents": 0,
            "wagered_cents": 0,
            "status": "completed",
            "granted_at": (datetime.now(UTC) - timedelta(days=5)).isoformat(),
            "promo_id": f"promo-{batch}",
        }
    )
    for member in ring:
        member.devices.append({"customer_id": member.id, "device_id": f"{batch}-shared-phone"})
    write_batch(client, plan)
    ids = submit(client, plan)
    market, other = f"{batch}-mo", f"{batch}-cs"
    fixture = rng.choice(FIXTURES)
    for mid, kind, label in (
        (market, "match_odds", "Match odds"),
        (other, "correct_score", "Correct score"),
    ):
        _ok(
            client.call(
                PLATFORM,
                "PUT",
                f"/ingest/markets/{mid}",
                {"name": f"{fixture}: {label}", "market_type": kind, "status": "open"},
            ),
            "market",
        )
    _ok(
        client.call(
            PLATFORM,
            "PUT",
            f"/ingest/promos/promo-{batch}",
            {
                "name": "Welcome offer",
                "turnover_multiple": 5,
                "eligible_market_types": ["match_odds"],
                "min_price": 1.5,
                "effective_from": (datetime.now(UTC) - timedelta(days=30)).isoformat(),
            },
        ),
        "promo",
    )
    at = datetime.now(UTC) - timedelta(days=2)
    trades = [
        # Churn: $200 eligible of $500 needed; the rest ineligible or under the minimum price.
        _trade(f"{churn.id}-t1", churn.id, market, "buy", 20_000, "2.1", at, f"promo-{batch}"),
        _trade(f"{churn.id}-t2", churn.id, other, "buy", 25_000, "6.5", at, f"promo-{batch}"),
        _trade(f"{churn.id}-t3", churn.id, market, "buy", 30_000, "1.12", at, f"promo-{batch}"),
        # Clean: small stakes, one side, nothing linked.
        _trade(f"{clean.id}-t1", clean.id, market, "buy", 500, "2.0", at, None),
    ]
    for n, member in enumerate(ring):
        trades.append(
            _trade(
                f"{member.id}-ring",
                member.id,
                market,
                "buy" if n % 2 == 0 else "sell",
                25_000,
                "2.0",
                at + timedelta(minutes=n),
                None,
            )
        )
    checked = _ok(client.call(PLATFORM, "POST", "/ingest/trades", {"trades": trades}), "trades")[
        "trade_reviews"
    ]
    reviews = {
        r["customer_id"]: r
        for r in _ok(client.call(OPS, "GET", "/trade-reviews?state=open"), "reviews")["items"]
        if r["customer_id"].startswith(f"{batch}-t")
    }
    f.check(
        "promo churn opens a review for turnover not met",
        "promo_turnover_not_met" in reviews.get(churn.id, {}).get("reasons", []),
    )
    groups = {reviews[m.id]["group_id"] for m in ring if m.id in reviews}
    f.check(
        "the linked ring opens one review each, in one group",
        all(m.id in reviews for m in ring) and len(groups) == 1,
        f"{sum(m.id in reviews for m in ring)}/3, {len(groups)} group(s)",
    )
    f.check("a clean trader opens no review", clean.id not in reviews)
    f.check(
        "the run checked every customer with new trades",
        checked is not None and checked["customers_checked"] >= 5,
    )
    _, codes, _ = _reasons(client, ids[churn.withdrawal.reference])
    f.check(
        "the churn customer's withdrawal is held by the open review", "trade_review_open" in codes
    )
    if churn.id in reviews:
        rid = reviews[churn.id]["id"]
        _ok(client.call(REVIEWER, "POST", f"/trade-reviews/{rid}/claim"), "claim review")
        decided = _ok(
            client.call(
                REVIEWER,
                "POST",
                f"/trade-reviews/{rid}/decision",
                {
                    "outcome": "void_promo",
                    "bonus_id": f"{churn.id}-bonus",
                    "note": "Bonus released without the turnover its terms require.",
                },
            ),
            "decide",
        )
        proposal = decided["decided"]["proposal"]
        action = _ok(client.call(OPS, "GET", f"/account-actions/{proposal['action_id']}"), "action")
        f.check(
            "void promo only proposes an account action",
            action["action"] == "void_promo"
            and action["status"] == "proposed"
            and action["write_back_state"] is None,
        )
    return f


def _trade(
    tid: str,
    cid: str,
    market: str,
    side: str,
    stake: int,
    price: str,
    at: datetime,
    promo: str | None,
) -> dict[str, Any]:
    body: dict[str, Any] = {
        "id": tid,
        "customer_id": cid,
        "market_id": market,
        "side": side,
        "stake_cents": stake,
        "price": float(price),
        "placed_at": at.isoformat(),
    }
    if promo:
        body["promo_id"] = promo
    return body


def actions_without_approval(client: Client) -> list[str]:
    """Every account action the admin was told about must have been approved first."""
    actions = _ok(client.call(OPS, "GET", "/account-actions?state=all"), "actions")
    unapproved = {"proposed", "claimed", "rejected", "withdrawn"}
    return [
        a["id"] for a in actions if a["write_back_state"] is not None and a["status"] in unapproved
    ]


FAMILY_NAMES = {
    "family_a": "A. Unknown processor status",
    "family_d": "D. Reject pending withdrawals",
    "family_documents": "Documents",
    "family_trades": "Trade reviews",
}


def run_families(client: Client, seed: int, batch: str) -> dict[str, Any]:
    """Each family on its own seeded customers. An error fails that family, never the others."""
    families = []
    for build in (family_a, family_d, family_documents, family_trades):
        rng = random.Random(f"{seed}-{build.__name__}")
        try:
            families.append(build(client, rng, batch))
        # An API failure is a failed family, reported with the rest.
        except Exception as error:
            failed = Family(FAMILY_NAMES[build.__name__])
            failed.error = str(error)[:500]
            families.append(failed)
    unapproved = actions_without_approval(client)
    return {"families": [f.report() for f in families], "actions_without_approval": unapproved}


def print_families(result: dict[str, Any]) -> None:
    for family in result["families"]:
        print(f"\n{family['family']}: {'PASS' if family['passed'] else 'FAIL'}")
        if family["error"]:
            print(f"  ERROR {family['error']}")
        for s in family["scenarios"]:
            mark = "pass" if s["passed"] else "FAIL"
            detail = f" ({s['detail']})" if s["detail"] else ""
            print(f"  {mark}  {s['name']}{detail}")
    print(f"\nAccount actions applied without approval: {len(result['actions_without_approval'])}")
