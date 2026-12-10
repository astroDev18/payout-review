"""The labelled scenarios. Each plants one situation into a clean profile and states, up front,
what a correct service must recommend and exactly which reason codes it must give.

`human` is what a reviewer decided under the old tooling, for shadow mode. Most match the
ground truth; a few are deliberate human mistakes, so shadow mode has something to catch.
"""

from collections.abc import Callable
from dataclasses import dataclass

from synthetic.profile import DAY, HOUR, Profile

APPROVE, HOLD, REJECT = "approve", "hold", "reject"


class World:
    """Lets a scenario create a second customer, such as one sharing a card or device."""

    def __init__(self, make_donor: Callable[[], Profile]) -> None:
        self.make_donor = make_donor


Plant = Callable[[Profile, World], None]


@dataclass(frozen=True)
class Scenario:
    name: str
    expected: str
    reasons: frozenset[str]
    sar: bool
    human: str
    plant: Plant
    # Processor events about the funding deposit, sent through the simulator adapter after the
    # withdrawal is submitted: the label is what the re-checks they trigger must conclude.
    # "WORD:partial" charges back a quarter of the deposit; "{batch}" is replaced by the batch ID.
    events: tuple[str, ...] = ()


def _nothing(profile: Profile, world: World) -> None:
    pass


def _customer(column: str, value: str) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        profile.customer[column] = value

    return plant


def _funding_deposit(status: str) -> Plant:
    """Change the deposit that funds this withdrawal: the newest one, after the last payout."""

    def plant(profile: Profile, world: World) -> None:
        profile.funding_deposit()["status"] = status

    return plant


def _winning_bet(status: str) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        profile.winning_bet()["status"] = status

    return plant


def _card(column: str, value: str) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        profile.card[column] = value

    return plant


def _all(*plants: Plant) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        for each in plants:
            each(profile, world)

    return plant


def _name_reordered(profile: Profile, world: World) -> None:
    first, last = profile.customer["full_name"].split(" ", 1)
    profile.card["holder_name"] = f"{last}, {first}"


def _accented_customer(profile: Profile, world: World) -> None:
    profile.customer["full_name"] = "José García"
    profile.card["holder_name"] = "Jose Garcia"


def _verified_trust(profile: Profile, world: World) -> None:
    last = profile.customer["full_name"].split(" ")[-1]
    profile.card.update(
        holder_name=f"{last} Family Trust", holder_type="trust", ownership_verified=True
    )


def _unverified_business(profile: Profile, world: World) -> None:
    last = profile.customer["full_name"].split(" ")[-1]
    profile.card.update(
        holder_name=f"{last} Holdings LLC", holder_type="business", ownership_verified=False
    )


def _name_mismatch(profile: Profile, world: World) -> None:
    profile.card["holder_name"] = "Morgan Stranger"


def _bonus(status: str, wagered: int, required: int) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        bonus_id = f"{profile.id}-bonus-1"
        granted = profile.now - 20 * DAY
        profile.bonuses.append(
            {
                "id": bonus_id,
                "customer_id": profile.id,
                "amount_cents": 5000,
                "wagering_required_cents": required,
                "wagered_cents": wagered,
                "status": status,
                "granted_at": granted,
            }
        )
        profile.add_ledger("bonus_credit", 5000, granted, bonus_id=bonus_id)

    return plant


def _alert(status: str) -> Plant:
    def plant(profile: Profile, world: World) -> None:
        profile.alerts.append(
            {
                "id": f"{profile.id}-alert-1",
                "customer_id": profile.id,
                "kind": "geolocation_mismatch",
                "status": status,
                "created_at": profile.now - 2 * DAY,
            }
        )

    return plant


def _no_reserve(profile: Profile, world: World) -> None:
    profile.withdrawal.reserved = False


def _short_reserve(profile: Profile, world: World) -> None:
    profile.withdrawal.reserve_cents = profile.withdrawal.amount_cents - 100


def _released_reserve(profile: Profile, world: World) -> None:
    profile.withdrawal.released = True


def _overdraw(profile: Profile, world: World) -> None:
    # More than the whole balance, and over 3x the usual payout, so both rules fire every time.
    profile.withdrawal.amount_cents = 3 * profile.typical_payout() + profile.ledger_total() + 100


def _unknown_ledger_kind(profile: Profile, world: World) -> None:
    profile.add_ledger("promo_adjustment", 500, profile.now - 10 * DAY)


def _balance_off_by_a_cent(profile: Profile, world: World) -> None:
    profile.balance_offset_cents = 1


def _someone_elses_card(profile: Profile, world: World) -> None:
    donor = world.make_donor()
    profile.withdrawal.payout_method_id = donor.card["id"]


def _new_bank_account(profile: Profile, world: World) -> None:
    method = profile.add_method(
        "bank_account", profile.customer["full_name"], "individual", profile.now - 2 * DAY
    )
    profile.withdrawal.payout_method_id = method["id"]


def _shared_device(profile: Profile, world: World) -> None:
    donor = world.make_donor()
    donor.devices.append({"customer_id": donor.id, "device_id": profile.devices[0]["device_id"]})


def _shared_card(profile: Profile, world: World) -> None:
    donor = world.make_donor()
    copy = dict(donor.card, id=f"{donor.id}-copied-card", fingerprint=profile.card["fingerprint"])
    donor.methods.append(copy)


def _fresh_deposit_no_play(profile: Profile, world: World) -> None:
    profile.add_deposit(profile.withdrawal.amount_cents, profile.now - DAY)


def _above_limit(profile: Profile, world: World) -> None:
    _large_history(profile)
    profile.withdrawal.amount_cents = 10_000_00
    profile.cover(profile.withdrawal.amount_cents)


def _rapid(profile: Profile, world: World) -> None:
    # Three more typical-sized payouts in the last nine hours: this is the fourth in 24 hours.
    amount = profile.withdrawal.amount_cents
    for hours_ago in (2, 5, 9):
        profile.add_payout(amount, profile.now - hours_ago * HOUR, HOUR / 2)
    profile.cover(amount)


def _unusual_amount(profile: Profile, world: World) -> None:
    profile.withdrawal.amount_cents = profile.typical_payout() * 7 // 2  # 3.5x typical.
    profile.cover(profile.withdrawal.amount_cents)


def _structuring(profile: Profile, world: World) -> None:
    _large_history(profile)
    for days_ago in (5, 3):
        profile.add_payout(9_500_00, profile.now - days_ago * DAY)
    profile.withdrawal.amount_cents = 9_600_00
    profile.cover(profile.withdrawal.amount_cents)


def _large_history(profile: Profile) -> None:
    """A long-standing high-value customer, with $5,000 typical payouts."""
    old = {p["id"] for p in profile.payouts}
    profile.payouts.clear()
    profile.ledger = [e for e in profile.ledger if e["withdrawal_reference"] not in old]
    for days_ago in (90, 55, 40):
        profile.add_payout(5_000_00, profile.now - days_ago * DAY)


SCENARIOS: list[Scenario] = [
    # Clean, including the edge cases that must still approve.
    Scenario("clean", APPROVE, frozenset(), False, APPROVE, _nothing),
    Scenario("name_reordered", APPROVE, frozenset(), False, HOLD, _name_reordered),
    Scenario("name_accented", APPROVE, frozenset(), False, APPROVE, _accented_customer),
    Scenario("verified_trust_account", APPROVE, frozenset(), False, APPROVE, _verified_trust),
    Scenario(
        "bonus_completed", APPROVE, frozenset(), False, APPROVE, _bonus("completed", 0, 50000)
    ),
    Scenario("risk_alert_closed", APPROVE, frozenset(), False, APPROVE, _alert("closed")),
    # 1. Account standing.
    Scenario(
        "kyc_pending",
        HOLD,
        frozenset({"kyc_not_verified"}),
        False,
        HOLD,
        _customer("kyc_status", "pending"),
    ),
    Scenario(
        "kyc_unknown_status",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        APPROVE,
        _customer("kyc_status", "in_review_v2"),
    ),
    Scenario(
        "account_suspended",
        HOLD,
        frozenset({"account_suspended"}),
        False,
        HOLD,
        _customer("account_status", "suspended"),
    ),
    Scenario(
        "account_on_hold",
        HOLD,
        frozenset({"account_on_hold"}),
        False,
        HOLD,
        _customer("account_status", "on_hold"),
    ),
    Scenario(
        "account_closed_for_fraud",
        REJECT,
        frozenset({"account_closed_for_fraud"}),
        False,
        REJECT,
        _customer("account_status", "closed_for_fraud"),
    ),
    # 2. Source of funds: the $500 deposit 30 days ago funds this balance.
    Scenario(
        "deposit_pending",
        HOLD,
        frozenset({"deposit_pending"}),
        False,
        HOLD,
        _funding_deposit("pending"),
    ),
    Scenario(
        "deposit_charged_back",
        REJECT,
        frozenset({"deposit_charged_back"}),
        True,
        REJECT,
        _funding_deposit("charged_back"),
    ),
    Scenario(
        "deposit_reversed",
        REJECT,
        frozenset({"deposit_reversed"}),
        True,
        REJECT,
        _funding_deposit("reversed"),
    ),
    Scenario(
        "deposit_unknown_status",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _funding_deposit("processing_v2"),
    ),
    # 3. Winnings settled.
    Scenario(
        "winnings_from_open_bet",
        HOLD,
        frozenset({"winnings_from_unsettled_bet"}),
        False,
        HOLD,
        _winning_bet("open"),
    ),
    Scenario(
        "bet_unknown_status",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _winning_bet("graded"),
    ),
    # 4. Balance integrity.
    Scenario(
        "balance_off_by_a_cent",
        HOLD,
        frozenset({"balance_ledger_mismatch"}),
        False,
        HOLD,
        _balance_off_by_a_cent,
    ),
    Scenario(
        "ledger_unknown_kind",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _unknown_ledger_kind,
    ),
    # Added: the wallet's reserve.
    Scenario(
        "funds_not_reserved", HOLD, frozenset({"funds_not_reserved"}), False, HOLD, _no_reserve
    ),
    Scenario(
        "reserve_amount_mismatch",
        HOLD,
        frozenset({"reservation_amount_mismatch"}),
        False,
        HOLD,
        _short_reserve,
    ),
    Scenario(
        "reserve_released",
        HOLD,
        frozenset({"reservation_released"}),
        False,
        HOLD,
        _released_reserve,
    ),
    Scenario(
        "insufficient_funds",
        REJECT,
        frozenset({"insufficient_funds", "unusual_amount"}),
        False,
        REJECT,
        _overdraw,
    ),
    # 5. Payout destination.
    Scenario(
        "payout_to_someone_elses_card",
        HOLD,
        frozenset(
            {
                "payout_method_not_owned",
                "payout_method_never_deposited",
                "payout_name_mismatch",
                "linked_accounts",
            }
        ),
        True,
        HOLD,
        _someone_elses_card,
    ),
    Scenario(
        "payout_to_new_bank_account",
        HOLD,
        frozenset({"payout_method_never_deposited", "payout_method_new"}),
        False,
        HOLD,
        _new_bank_account,
    ),
    Scenario(
        "payout_method_unknown_kind",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _card("kind", "crypto_wallet"),
    ),
    # 6. Name match.
    Scenario(
        "name_mismatch", HOLD, frozenset({"payout_name_mismatch"}), False, HOLD, _name_mismatch
    ),
    Scenario(
        "business_account_unverified",
        HOLD,
        frozenset({"business_account_unverified"}),
        False,
        HOLD,
        _unverified_business,
    ),
    Scenario(
        "holder_type_unknown",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _card("holder_type", "partnership"),
    ),
    # 7-9. Behaviour.
    Scenario(
        "deposit_then_withdraw",
        HOLD,
        frozenset({"deposit_then_withdraw"}),
        True,
        APPROVE,
        _fresh_deposit_no_play,
    ),
    Scenario("linked_device", HOLD, frozenset({"linked_accounts"}), True, APPROVE, _shared_device),
    Scenario("linked_card", HOLD, frozenset({"linked_accounts"}), True, HOLD, _shared_card),
    Scenario(
        "above_limit",
        HOLD,
        frozenset({"withdrawal_above_limit"}),
        False,
        HOLD,
        _above_limit,
    ),
    Scenario("rapid_withdrawals", HOLD, frozenset({"rapid_withdrawals"}), False, APPROVE, _rapid),
    Scenario("unusual_amount", HOLD, frozenset({"unusual_amount"}), False, HOLD, _unusual_amount),
    Scenario(
        "structuring",
        HOLD,
        frozenset({"possible_structuring"}),
        True,
        APPROVE,
        _structuring,
    ),
    # 10. Promotions.
    Scenario(
        "bonus_wagering_incomplete",
        HOLD,
        frozenset({"bonus_wagering_incomplete"}),
        False,
        HOLD,
        _bonus("active", 10000, 50000),
    ),
    Scenario(
        "bonus_unknown_status",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _bonus("paused", 0, 50000),
    ),
    # Added: alerts from other risk systems.
    Scenario("open_risk_alert", HOLD, frozenset({"open_risk_alert"}), False, HOLD, _alert("open")),
    Scenario(
        "risk_alert_unknown_status",
        HOLD,
        frozenset({"unrecognized_state"}),
        False,
        HOLD,
        _alert("escalated"),
    ),
    # Several faults at once: reject outranks hold, and every reason is reported.
    Scenario(
        "several_holds",
        HOLD,
        frozenset({"kyc_not_verified", "deposit_pending", "linked_accounts"}),
        True,
        HOLD,
        _all(
            _customer("kyc_status", "pending"),
            _funding_deposit("pending"),
            _shared_device,
        ),
    ),
    # 13. What the processors report, after the withdrawal was submitted.
    Scenario(
        "processor_chargeback_after_submit",
        REJECT,
        frozenset({"deposit_charged_back", "processor_case_open"}),
        True,
        REJECT,
        _nothing,
        ("CB_OPEN",),
    ),
    Scenario(
        "processor_partial_chargeback",
        REJECT,
        frozenset({"deposit_charged_back", "processor_case_open"}),
        True,
        REJECT,
        _nothing,
        ("CB_OPEN:partial",),
    ),
    Scenario(
        "processor_chargeback_reversed",
        APPROVE,
        frozenset(),
        False,
        HOLD,
        _nothing,
        ("CB_OPEN", "CB_WON"),
    ),
    Scenario(
        "processor_ach_return",
        REJECT,
        frozenset({"deposit_reversed", "processor_case_open"}),
        True,
        REJECT,
        _nothing,
        ("RETURNED",),
    ),
    Scenario(
        "processor_unknown_status",
        HOLD,
        frozenset({"processor_status_unknown"}),
        False,
        APPROVE,
        _nothing,
        # A realistic word the simulator doesn't know yet, picked at send time (evaluate.py).
        ("{unknown}",),
    ),
    Scenario(
        "chargeback_and_name_mismatch",
        REJECT,
        frozenset({"deposit_charged_back", "payout_name_mismatch"}),
        True,
        REJECT,
        _all(_funding_deposit("charged_back"), _name_mismatch),
    ),
]


def by_name(name: str) -> Scenario:
    return next(scenario for scenario in SCENARIOS if scenario.name == name)
