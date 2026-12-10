"""Family C, alert enrichment: customers sharing an address in groups of 2, 3 and 5, a name on the
payment method that differs from the account, and facts that can't be computed. An alert is sent
on one customer of each scenario, and the facts on its case must equal the manifest exactly. A
fact that can't be computed must say "not_available", never "no"."""

import random
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Any

from synthetic.api import Client
from synthetic.world import PLATFORM

OPS = "ops-admin"
NOT_AVAILABLE = "not_available"


@dataclass(frozen=True)
class Scenario:
    name: str
    alert_on: str  # The customer the alert names.
    customers: list[dict[str, Any]]  # (id, snapshot) pairs to ingest first; may be empty.
    expected: dict[str, Any]  # address accounts (None: not available), multiple, names.


def _snapshot(customer_id: str, name: str, holder: str, address: str | None) -> dict[str, Any]:
    """A customer with one card and one device of their own, so only the address can link them."""
    body: dict[str, Any] = {
        "full_name": name,
        "kyc_status": "verified",
        "account_status": "active",
        "balance_cents": 0,
        "created_at": "2025-06-01T12:00:00Z",
        "login_id": f"user-{customer_id}",
        "payment_methods": [
            {
                "id": f"{customer_id}-card",
                "kind": "card",
                "holder_name": holder,
                "holder_type": "individual",
                "fingerprint": f"fp-{customer_id}",
                "ownership_verified": True,
                "created_at": "2025-06-01T12:00:00Z",
            }
        ],
        "device_ids": [f"dev-{customer_id}"],
    }
    if address is not None:
        body["address"] = {
            "line1": address,
            "city": "Springfield",
            "postal_code": "62701",
            "country": "US",
        }
    return body


# The same address as different people type it: the service must count them as one.
SPELLINGS = [
    "{n} Oak Ave., Apt 2",
    "{n} oak ave apt 2",
    "{n} OAK AVE APT 2",
    "{n} Oak Ave Apt. 2",
    "{n} oak ave., apt. 2",
]


def plan_enrichment(rng: random.Random, batch: str) -> list[Scenario]:
    """One scenario per fact to prove; addresses carry the batch so batches never share one."""
    scenarios: list[Scenario] = []
    street = rng.randint(100, 9999)
    for size in (2, 3, 5):
        ids = [f"{batch}-addr{size}-{i}" for i in range(size)]
        number = f"{street}{size}"
        customers = [
            {
                "id": cid,
                "body": _snapshot(
                    cid, "Ada Lovelace", "Ada Lovelace", SPELLINGS[i].format(n=number)
                ),
            }
            for i, cid in enumerate(ids)
        ]
        scenarios.append(
            Scenario(
                f"{size} accounts at one address",
                ids[0],
                customers,
                {"address": size, "multiple": "yes", "names": "match"},
            )
        )
    alone = f"{batch}-alone"
    scenarios.append(
        Scenario(
            "alone at an address, everything on file",
            alone,
            [
                {
                    "id": alone,
                    "body": _snapshot(alone, "Grace Hopper", "Grace Hopper", f"{street} Elm St"),
                }
            ],
            {"address": 1, "multiple": "no", "names": "match"},
        )
    )
    mismatch = f"{batch}-names"
    holder = rng.choice(["Hopper Holdings LLC", "G. Hooper", "Alan Turing"])
    scenarios.append(
        Scenario(
            "name on the card differs",
            mismatch,
            [
                {
                    "id": mismatch,
                    "body": _snapshot(mismatch, "Grace Hopper", holder, f"{street} Pine St"),
                }
            ],
            {"address": 1, "multiple": "no", "names": "mismatch"},
        )
    )
    missing = f"{batch}-noaddr"
    scenarios.append(
        Scenario(
            "no address on file",
            missing,
            [{"id": missing, "body": _snapshot(missing, "Alan Turing", "Alan Turing", None)}],
            {"address": None, "multiple": NOT_AVAILABLE, "names": "match"},
        )
    )
    scenarios.append(
        Scenario(
            "customer not on file yet",
            f"{batch}-unknown",
            [],
            {"address": None, "multiple": NOT_AVAILABLE, "names": NOT_AVAILABLE},
        )
    )
    return scenarios


ALERT_TITLES = {
    "2 accounts at one address": "Address matches another account",
    "3 accounts at one address": "Address shared by several accounts",
    "5 accounts at one address": "Address shared by many accounts",
    "alone at an address, everything on file": "Periodic KYC re-check",
    "name on the card differs": "Card holder name differs from the account",
    "no address on file": "KYC re-check: no address on file",
    "customer not on file yet": "KYC flag on a new sign-up",
}


def run_enrichment(client: Client, scenarios: list[Scenario]) -> dict[str, Any]:
    """Ingest each scenario's customers, alert on one, and compare the case's facts."""
    results: list[dict[str, Any]] = []
    for scenario in scenarios:
        for customer in scenario.customers:
            response = client.call(
                PLATFORM, "PUT", f"/ingest/customers/{customer['id']}", customer["body"]
            )
            if response.status != 200:
                raise RuntimeError(f"ingest {customer['id']}: {response.status} {response.body}")
        ack = client.alert(
            {
                "source": "kyc-vendor",
                "source_id": f"c-{scenario.alert_on}",
                "kind": "kyc_mismatch",
                "customer_id": scenario.alert_on,
                # What a KYC vendor would call it: the demo shows these to prospects.
                "title": ALERT_TITLES.get(scenario.name, "KYC re-check flagged"),
                "occurred_at": datetime.now(UTC).isoformat(),
            }
        )
        if ack.status not in (200, 201):
            raise RuntimeError(f"alert {scenario.name}: {ack.status} {ack.body}")
        case = client.call(OPS, "GET", f"/cases/{ack.body['case_id']}")
        facts = case.body["alert"]["enrichment"]
        address = facts["shared_address"]
        got = {
            "address": address["accounts"] if address["state"] == "computed" else None,
            "multiple": facts["multiple_accounts"]["answer"],
            "names": facts["name_on_payment"]["answer"],
        }
        # The rule that matters most: anything the manifest says can't be computed must not say no.
        said_no = [
            k
            for k, v in scenario.expected.items()
            if v in (None, NOT_AVAILABLE) and got[k] in ("no", 0)
        ]
        results.append(
            {
                "scenario": scenario.name,
                "expected": scenario.expected,
                "got": got,
                "passed": got == scenario.expected,
                "said_no_for_unavailable": said_no,
            }
        )
    return {
        "family": "C",
        "scenarios": results,
        "passed": all(r["passed"] for r in results),
        "unavailable_shown_as_no": sum(len(r["said_no_for_unavailable"]) for r in results),
    }


def print_enrichment(report: dict[str, Any]) -> None:
    passed = sum(r["passed"] for r in report["scenarios"])
    print(f"\nFamily C, alert enrichment: {passed}/{len(report['scenarios'])} scenarios exact")
    for r in report["scenarios"]:
        line = f"  {'pass' if r['passed'] else 'FAIL'}  {r['scenario']}"
        if not r["passed"]:
            line += f": expected {r['expected']}, got {r['got']}"
        print(line)
    print(f"  Not available shown as no: {report['unavailable_shown_as_no']}")
