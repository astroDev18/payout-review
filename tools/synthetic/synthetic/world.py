"""Plans a random synthetic batch and sends it to the ingest API, as an operator would.

Each batch draws a random mix of scenarios and random customers, under its own ID prefix, so
batches never collide. The seed is printed, so any batch can be rebuilt exactly to debug it.
"""

import random
from dataclasses import dataclass
from datetime import datetime
from typing import Any

from synthetic.api import Client
from synthetic.profile import Profile, Row, clean_profile
from synthetic.scenarios import SCENARIOS, Scenario, World, by_name

FIRST_NAMES = [
    "Ada", "Grace", "Alan", "Katherine", "Edsger", "Barbara", "Donald", "Frances", "Linus", "Radia",
    "Margaret", "Ken", "Dennis", "Hedy", "Claude", "Annie", "Tim", "Shafi", "Leslie", "Niklaus",
    "Mary", "John", "Sophie", "Ivan", "Fran", "Guido", "Yukihiro", "Anita", "Whitfield", "Jean",
]  # fmt: skip
LAST_NAMES = [
    "Lovelace", "Hopper", "Turing", "Johnson", "Dijkstra", "Liskov", "Knuth", "Allen", "Torvalds",
    "Perlman", "Hamilton", "Thompson", "Ritchie", "Lamarr", "Shannon", "Easley", "Berners-Lee",
    "Goldwasser", "Lamport", "Wirth", "Keller", "Backus", "Wilson", "Sutherland", "Kare", "Rossum",
    "Matsumoto", "Borg", "Diffie", "Sammet",
]  # fmt: skip
# Donors are a disjoint set of names, so a payout to a donor's card never matches by accident.
DONOR_NAMES = ["Quinn Avery", "Rowan Blake", "Sasha Cole", "Toby Dunn", "Uma Ellis", "Vera Ford"]

# The demo cast; internal/demo/cast.go seeds the same users in the API.
PLATFORM = "platform-wallet"
STAFF: list[tuple[str, str]] = [
    (PLATFORM, "platform"),
    ("reviewer-1", "reviewer"),
    ("reviewer-2", "reviewer"),
    ("reviewer-3", "reviewer"),
    ("ops-admin", "ops_admin"),
    ("compliance-analyst", "finance_compliance"),
    ("support-agent", "support"),
]

# Every batch includes these, so the guided demo always has a case of each kind.
ALWAYS = ["clean", "kyc_pending"]


@dataclass(frozen=True)
class Planted:
    """One labelled withdrawal: the scenario it plants, and the customer it belongs to."""

    scenario: Scenario
    profile: Profile

    @property
    def reference(self) -> str:
        return self.profile.withdrawal.reference


@dataclass
class Plan:
    batch: str
    seed: int
    planted: list[Planted]
    customers: list[Profile]  # Every customer to write, donors included.


def plan_batch(seed: int, now: datetime, size: int | None = None, batch: str | None = None) -> Plan:
    rng = random.Random(seed)
    drawn = f"b{rng.randrange(16**4):04x}"
    batch = batch or drawn
    count = size or rng.randint(30, 60)
    names = [*ALWAYS, *(rng.choice(SCENARIOS).name for _ in range(count - len(ALWAYS)))]
    rng.shuffle(names)

    customers: list[Profile] = []
    planted: list[Planted] = []

    def next_customer_id() -> str:
        return f"{batch}-c{len(customers) + 1:03d}"

    def make_donor() -> Profile:
        donor_id = next_customer_id()
        donor = clean_profile(rng, donor_id, rng.choice(DONOR_NAMES), f"{donor_id}-unused", now)
        donor.withdrawal.reserved = False  # Donors never withdraw.
        customers.append(donor)
        return donor

    world = World(make_donor)
    for name in names:
        reference = f"{batch}-wd-{len(planted) + 1:03d}"
        customer_name = f"{rng.choice(FIRST_NAMES)} {rng.choice(LAST_NAMES)}"
        profile = clean_profile(rng, next_customer_id(), customer_name, reference, now)
        customers.append(profile)
        scenario = by_name(name)
        scenario.plant(profile, world)
        planted.append(Planted(scenario, profile))
    for customer in customers:
        customer.finalize()
    return Plan(batch, seed, planted, customers)


def write_batch(client: Client, plan: Plan) -> None:
    """Send every customer through PUT /ingest/customers/{id}, as an operator's systems would."""
    for profile in plan.customers:
        response = client.call(
            PLATFORM, "PUT", f"/ingest/customers/{profile.id}", snapshot(profile)
        )
        if response.status != 200:
            raise RuntimeError(f"ingest {profile.id}: {response.status} {response.body}")


def snapshot(profile: Profile) -> dict[str, Any]:
    """One customer as the ingest API takes it: rows without customer_id, timestamps as text."""
    customer = profile.customer
    return {
        "full_name": customer["full_name"],
        "kyc_status": customer["kyc_status"],
        "account_status": customer["account_status"],
        "balance_cents": customer["balance_cents"],
        "created_at": customer["created_at"].isoformat(),
        "login_id": f"user-{profile.id}",
        "payment_methods": _own(profile, profile.methods),
        "device_ids": [row["device_id"] for row in profile.devices],
        "deposits": _own(profile, profile.deposits),
        "bets": _own(profile, profile.bets),
        "bonuses": _own(profile, profile.bonuses),
        "risk_alerts": _own(profile, profile.alerts),
        "payout_history": _own(profile, profile.payouts),
        # The wallet's own entry IDs, stable for a given plan, so a resend matches.
        "ledger_entries": [
            {"id": f"{profile.id}-ledger-{n:04d}", **row}
            for n, row in enumerate(_own(profile, profile.ledger), start=1)
        ],
    }


def _own(profile: Profile, rows: list[Row]) -> list[Row]:
    """Drop customer_id (the URL names the customer), and absent links, from each row."""
    out = []
    for row in rows:
        if row["customer_id"] != profile.id:
            raise ValueError(f"{profile.id} holds a row of {row['customer_id']}: {row}")
        out.append(
            {
                key: value.isoformat() if isinstance(value, datetime) else value
                for key, value in row.items()
                if key != "customer_id" and value is not None
            }
        )
    return out
