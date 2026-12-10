"""One synthetic customer as upstream rows: account, cards, deposits, bets, ledger and payouts.

A clean profile is random, but built inside bounds that keep it clean: payouts never within a day,
a settled funding deposit older than 72 hours, a withdrawal at most 1.5x the usual payout, and
amounts well under the structuring floor. Scenarios then plant exactly one fault, so every label
is known to be correct by construction, whatever the random draw.
"""

import random
from dataclasses import dataclass, field
from datetime import datetime, timedelta
from typing import Any

DAY = timedelta(days=1)
HOUR = timedelta(hours=1)

Row = dict[str, Any]


@dataclass
class Withdrawal:
    """What the operator's wallet sends us, and what it reserved in the ledger first."""

    reference: str
    payout_method_id: str
    amount_cents: int
    customer_requested_at: datetime
    reserve_cents: int | None = None  # None means the wallet reserved exactly amount_cents.
    reserved: bool = True
    released: bool = False


@dataclass
class Profile:
    customer: Row
    withdrawal: Withdrawal
    now: datetime
    methods: list[Row] = field(default_factory=list)
    devices: list[Row] = field(default_factory=list)
    deposits: list[Row] = field(default_factory=list)
    bets: list[Row] = field(default_factory=list)
    bonuses: list[Row] = field(default_factory=list)
    alerts: list[Row] = field(default_factory=list)
    payouts: list[Row] = field(default_factory=list)
    ledger: list[Row] = field(default_factory=list)
    winning_bets: list[str] = field(default_factory=list)
    balance_offset_cents: int = 0  # Non-zero only to plant a balance/ledger mismatch.

    @property
    def id(self) -> str:
        return str(self.customer["id"])

    @property
    def card(self) -> Row:
        return self.methods[0]

    def funding_deposit(self) -> Row:
        """The newest deposit: the one that funds this withdrawal."""
        return max(self.deposits, key=lambda d: d["created_at"])

    def winning_bet(self) -> Row:
        return next(b for b in self.bets if b["id"] in self.winning_bets)

    def typical_payout(self) -> int:
        """The lower median of past payouts, as the velocity check defines "typical"."""
        amounts = sorted(int(p["amount_cents"]) for p in self.payouts)
        return amounts[(len(amounts) - 1) // 2]

    def ledger_total(self) -> int:
        return sum(entry["amount_cents"] for entry in self.ledger)

    def add_method(self, kind: str, holder_name: str, holder_type: str, added: datetime) -> Row:
        method_id = f"{self.id}-{kind}-{len(self.methods) + 1}"
        method = {
            "id": method_id,
            "customer_id": self.id,
            "kind": kind,
            "holder_name": holder_name,
            "holder_type": holder_type,
            "fingerprint": f"{method_id}-fp",
            "ownership_verified": True,
            "created_at": added,
        }
        self.methods.append(method)
        return method

    def add_deposit(self, cents: int, at: datetime, status: str = "settled") -> Row:
        deposit = {
            "id": f"{self.id}-dep-{len(self.deposits) + 1}",
            "customer_id": self.id,
            "payment_method_id": self.card["id"],
            "amount_cents": cents,
            "status": status,
            "created_at": at,
        }
        self.deposits.append(deposit)
        self.add_ledger("deposit", cents, at, deposit_id=deposit["id"])
        return deposit

    def add_top_up(self, cents: int) -> None:
        """An old deposit, before any payout, so it funds the balance but not this withdrawal."""
        first_payout = min((p["requested_at"] for p in self.payouts), default=self.now - 30 * DAY)
        self.add_deposit(cents, first_payout - 2 * DAY)

    def cover(self, amount_cents: int) -> None:
        """Top up just enough that the balance covers amount_cents after the reserve."""
        shortfall = amount_cents - self.ledger_total()
        if shortfall > 0:
            self.add_top_up(shortfall + 100_00)

    def add_bet(self, stake_cents: int, at: datetime, winnings_cents: int = 0) -> Row:
        bet = {
            "id": f"{self.id}-bet-{len(self.bets) + 1}",
            "customer_id": self.id,
            "stake_cents": stake_cents,
            "status": "settled",
            "placed_at": at,
        }
        self.bets.append(bet)
        self.add_ledger("stake", -stake_cents, at, bet_id=str(bet["id"]))
        if winnings_cents:
            self.winning_bets.append(str(bet["id"]))
            self.add_ledger("winnings", winnings_cents, at + HOUR, bet_id=str(bet["id"]))
        return bet

    def add_payout(self, cents: int, requested: datetime, paid_after: timedelta = HOUR) -> Row:
        payout = {
            "id": f"{self.id}-pay-{len(self.payouts) + 1}",
            "customer_id": self.id,
            "payment_method_id": self.card["id"],
            "amount_cents": cents,
            "requested_at": requested,
            "paid_at": requested + paid_after,
        }
        self.payouts.append(payout)
        self.add_ledger("withdrawal_reserve", -cents, requested, withdrawal_reference=payout["id"])
        return payout

    def add_ledger(self, kind: str, cents: int, at: datetime, **link: str) -> None:
        self.ledger.append(
            {
                "customer_id": self.id,
                "kind": kind,
                "amount_cents": cents,
                "deposit_id": link.get("deposit_id"),
                "bet_id": link.get("bet_id"),
                "bonus_id": link.get("bonus_id"),
                "withdrawal_reference": link.get("withdrawal_reference"),
                "created_at": at,
            }
        )

    def finalize(self) -> None:
        """Add the wallet's reserve for the withdrawal, then set the balance from the ledger."""
        w = self.withdrawal
        reserve = w.amount_cents if w.reserve_cents is None else w.reserve_cents
        if w.reserved:
            self.add_ledger(
                "withdrawal_reserve", -reserve, self.now, withdrawal_reference=w.reference
            )
        if w.released:
            self.add_ledger(
                "withdrawal_release", reserve, self.now, withdrawal_reference=w.reference
            )
        self.customer["balance_cents"] = self.ledger_total() + self.balance_offset_cents


def dollars(rng: random.Random, low: int, high: int) -> int:
    """A random whole-dollar amount, in cents."""
    return rng.randint(low, high) * 100


def customer_wait(draw: int) -> timedelta:
    """How long ago the customer asked, from one draw in 0..999, so the queue shows every SLA state:
    55% inside the 2-hour SLA, 20% within 30 minutes of it, 20% overdue, 5% waiting over a day."""
    if draw < 550:
        minutes = draw * 90 // 550
    elif draw < 750:
        minutes = 90 + (draw - 550) * 30 // 200
    elif draw < 950:
        minutes = 120 + (draw - 750) * (22 * 60) // 200
    else:
        minutes = 24 * 60 + (draw - 950) * (12 * 60) // 50
    return timedelta(minutes=minutes)


def clean_profile(
    rng: random.Random, customer_id: str, name: str, reference: str, now: datetime
) -> Profile:
    """A random customer who passes every check."""
    since_days = rng.randint(150, 1000)
    waited = customer_wait(rng.randint(0, 999))
    profile = Profile(
        customer={
            "id": customer_id,
            "full_name": name,
            "kyc_status": "verified",
            "account_status": "active",
            "balance_cents": 0,
            "created_at": now - since_days * DAY,
        },
        withdrawal=Withdrawal(reference, "", 0, now - waited),
        now=now,
    )
    added = now - rng.randint(40, since_days - 5) * DAY
    profile.withdrawal.payout_method_id = profile.add_method("card", name, "individual", added)[
        "id"
    ]
    profile.devices.append({"customer_id": customer_id, "device_id": f"{customer_id}-device"})

    # Past payouts: 3 to 6, around a typical amount, the latest 12 to 60 days ago. Capping the
    # typical amount keeps even the largest planted withdrawal under the $9,000 structuring floor.
    typical = dollars(rng, 50, 600)
    last_payout_days = rng.randint(12, 60)
    earlier_days = rng.sample(range(last_payout_days + 1, 140), rng.randint(2, 5))
    for days_ago in sorted([*earlier_days, last_payout_days], reverse=True):
        profile.add_payout(typical * rng.randint(80, 120) // 100, now - days_ago * DAY)

    # Older deposits, then one funding deposit after the last payout: settled, over 72 hours old.
    for _ in range(rng.randint(1, 3)):
        profile.add_deposit(
            typical * rng.randint(30, 100) // 100, now - rng.randint(141, 160) * DAY
        )
    funding_days = rng.randint(4, last_payout_days - 1)
    profile.add_deposit(typical * rng.randint(30, 100) // 100, now - funding_days * DAY)

    # Settled bets; the first always wins, so a winnings credit exists to plant faults into.
    for index in range(rng.randint(3, 9)):
        stake = typical * rng.randint(5, 25) // 100
        winnings = stake * rng.randint(2, 3) if index == 0 or rng.random() < 0.3 else 0
        profile.add_bet(stake, now - rng.randint(5, 150) * DAY, winnings)

    # Harmless history every check must pass.
    if rng.random() < 0.3:
        profile.alerts.append(
            {
                "id": f"{customer_id}-alert-old",
                "customer_id": customer_id,
                "kind": "login_velocity",
                "status": "closed",
                "created_at": now - rng.randint(30, 300) * DAY,
            }
        )

    # The withdrawal: half to one and a half times the usual payout, and a balance to cover it.
    amount = max(1000, profile.typical_payout() * rng.randint(50, 150) // 100)
    profile.withdrawal.amount_cents = amount
    target_balance = amount * rng.randint(150, 300) // 100
    if profile.ledger_total() < target_balance:
        profile.add_top_up(target_balance - profile.ledger_total())
    return profile
