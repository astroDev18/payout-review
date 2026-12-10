package investigation

import (
	"slices"
	"testing"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

var now = time.Date(2026, 11, 25, 15, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func ref(s string) *string { return &s }

func ago(d time.Duration) time.Time { return now.Add(-d) }

// clean is a customer every check passes: the baseline each test plants one fault into.
func clean() (CustomerContext, Candidate) {
	paid := func(d time.Duration) *time.Time { t := ago(d).Add(time.Hour); return &t }
	c := CustomerContext{
		Customer: db.Customer{
			ID:            "c1",
			FullName:      "Ada Lovelace",
			KycStatus:     "verified",
			AccountStatus: "active",
			BalanceCents:  90000,
		},
		PayoutMethod: db.PaymentMethod{
			ID: "card", CustomerID: "c1", Kind: "card", HolderName: "Ada Lovelace", HolderType: "individual",
			Fingerprint: "fp", OwnershipVerified: true, CreatedAt: ago(200 * day),
		},
		Deposits: []db.Deposit{
			{
				ID:              "d1",
				CustomerID:      "c1",
				PaymentMethodID: "card",
				AmountCents:     50000,
				Status:          "settled",
				CreatedAt:       ago(100 * day),
			},
			{
				ID:              "d2",
				CustomerID:      "c1",
				PaymentMethodID: "card",
				AmountCents:     50000,
				Status:          "settled",
				CreatedAt:       ago(30 * day),
			},
		},
		Bets: []db.Bet{
			{ID: "b1", CustomerID: "c1", StakeCents: 5000, Status: "settled", PlacedAt: ago(20 * day)},
		},
		Ledger: []db.LedgerEntry{
			{ID: 1, Kind: "deposit", AmountCents: 50000},
			{ID: 2, Kind: "deposit", AmountCents: 50000},
			{ID: 3, Kind: "stake", AmountCents: -5000, BetID: ref("b1")},
			{ID: 4, Kind: "winnings", AmountCents: 15000, BetID: ref("b1")},
			{ID: 5, Kind: "withdrawal_reserve", AmountCents: -20000, WithdrawalReference: ref("w1")},
		},
		PastRequests: []PastRequest{
			{AmountCents: 20000, RequestedAt: ago(90 * day), PaidAt: paid(90 * day)},
			{AmountCents: 20000, RequestedAt: ago(60 * day), PaidAt: paid(60 * day)},
			{AmountCents: 20000, RequestedAt: ago(40 * day), PaidAt: paid(40 * day)},
		},
	}
	return c, Candidate{
		CustomerID:        "c1",
		PayoutMethodID:    "card",
		AmountCents:       20000,
		ExternalReference: "w1",
		RequestedAt:       now,
	}
}

func codes(result CheckResult) []ReasonCode {
	var out []ReasonCode
	for _, reason := range result.Reasons {
		out = append(out, reason.Code)
	}
	return out
}

func TestCleanCustomerPassesEveryCheck(t *testing.T) {
	c, w := clean()
	investigation := Investigate(c, w, BuiltInPolicy())
	for _, result := range investigation.Results {
		if result.Outcome != OutcomePass {
			t.Errorf("%s: %s %v", result.Check, result.Outcome, codes(result))
		}
	}
	if investigation.Recommendation != domain.RecommendApprove {
		t.Fatalf("recommendation = %s, want approve", investigation.Recommendation)
	}
}

func TestEachPlantedFaultStopsApproval(t *testing.T) {
	tests := []struct {
		name     string
		plant    func(*CustomerContext, *Candidate)
		want     ReasonCode
		severity Severity
		hard     bool
	}{
		{
			"kyc pending",
			func(c *CustomerContext, _ *Candidate) { c.Customer.KycStatus = "pending" },
			ReasonKycNotVerified,
			SeverityHold,
			true,
		},
		{
			"kyc unknown",
			func(c *CustomerContext, _ *Candidate) { c.Customer.KycStatus = "verified_v2" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{
			"suspended",
			func(c *CustomerContext, _ *Candidate) { c.Customer.AccountStatus = "suspended" },
			ReasonAccountSuspended,
			SeverityHold,
			true,
		},
		{
			"on hold",
			func(c *CustomerContext, _ *Candidate) { c.Customer.AccountStatus = "on_hold" },
			ReasonAccountOnHold,
			SeverityHold,
			true,
		},
		{
			"closed for fraud",
			func(c *CustomerContext, _ *Candidate) { c.Customer.AccountStatus = "closed_for_fraud" },
			ReasonAccountClosedForFraud,
			SeverityReject,
			true,
		},
		{
			"deposit pending",
			func(c *CustomerContext, _ *Candidate) { c.Deposits[1].Status = "pending" },
			ReasonDepositPending,
			SeverityHold,
			false,
		},
		{
			"deposit reversed",
			func(c *CustomerContext, _ *Candidate) { c.Deposits[1].Status = "reversed" },
			ReasonDepositReversed,
			SeverityReject,
			true,
		},
		{
			"deposit charged back",
			func(c *CustomerContext, _ *Candidate) { c.Deposits[1].Status = "charged_back" },
			ReasonDepositChargedBack,
			SeverityReject,
			true,
		},
		{
			"deposit status unknown",
			func(c *CustomerContext, _ *Candidate) { c.Deposits[1].Status = "processing_v2" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{
			"winnings from open bet",
			func(c *CustomerContext, _ *Candidate) { c.Bets[0].Status = "open" },
			ReasonWinningsFromUnsettledBet,
			SeverityHold,
			false,
		},
		{
			"winnings from unknown bet status",
			func(c *CustomerContext, _ *Candidate) { c.Bets[0].Status = "graded" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{
			"winnings naming no bet",
			func(c *CustomerContext, _ *Candidate) { c.Ledger[3].BetID = ref("missing") },
			ReasonWinningsWithoutBet,
			SeverityHold,
			true,
		},
		{
			"balance off by a cent",
			func(c *CustomerContext, _ *Candidate) { c.Customer.BalanceCents++ },
			ReasonBalanceLedgerMismatch,
			SeverityHold,
			true,
		},
		{
			"unknown ledger kind",
			func(c *CustomerContext, _ *Candidate) { c.Ledger[0].Kind = "promo_adjustment" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{
			"no reserve",
			func(_ *CustomerContext, w *Candidate) { w.ExternalReference = "w2" },
			ReasonFundsNotReserved,
			SeverityHold,
			true,
		},
		{"reserve released", func(c *CustomerContext, _ *Candidate) {
			c.Ledger = append(
				c.Ledger,
				db.LedgerEntry{
					ID:                  6,
					Kind:                "withdrawal_release",
					AmountCents:         20000,
					WithdrawalReference: ref("w1"),
				},
			)
			c.Customer.BalanceCents += 20000
		}, ReasonReservationReleased, SeverityHold, true},
		{
			"reserve for another amount",
			func(_ *CustomerContext, w *Candidate) { w.AmountCents = 25000 },
			ReasonReservationAmountMismatch,
			SeverityHold,
			true,
		},
		{"overdrawn", func(c *CustomerContext, _ *Candidate) {
			c.Ledger = append(c.Ledger, db.LedgerEntry{ID: 6, Kind: "stake", AmountCents: -200000})
			c.Customer.BalanceCents -= 200000
		}, ReasonInsufficientFunds, SeverityReject, true},
		{
			"someone else's method",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.CustomerID = "c2" },
			ReasonPayoutMethodNotOwned,
			SeverityHold,
			true,
		},
		{
			"never deposited from",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.ID = "bank" },
			ReasonPayoutMethodNeverDeposited,
			SeverityHold,
			false,
		},
		{
			"new method",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.CreatedAt = ago(2 * day) },
			ReasonPayoutMethodNew,
			SeverityHold,
			false,
		},
		{
			"unknown method kind",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.Kind = "crypto_wallet" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{
			"name mismatch",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.HolderName = "Grace Hopper" },
			ReasonPayoutNameMismatch,
			SeverityHold,
			false,
		},
		{"unverified business", func(c *CustomerContext, _ *Candidate) {
			c.PayoutMethod.HolderName, c.PayoutMethod.HolderType, c.PayoutMethod.OwnershipVerified = "Analytical Engines LLC", "business", false
		}, ReasonBusinessAccountUnverified, SeverityHold, false},
		{
			"unknown holder type",
			func(c *CustomerContext, _ *Candidate) { c.PayoutMethod.HolderType = "partnership" },
			ReasonUnrecognizedState,
			SeverityHold,
			true,
		},
		{"deposit then withdraw", func(c *CustomerContext, _ *Candidate) {
			c.Deposits = append(
				c.Deposits,
				db.Deposit{
					ID:              "d3",
					PaymentMethodID: "card",
					AmountCents:     30000,
					Status:          "settled",
					CreatedAt:       ago(day),
				},
			)
		}, ReasonDepositThenWithdraw, SeverityHold, false},
		{"linked card", func(c *CustomerContext, _ *Candidate) {
			c.Links = []Link{{CustomerID: "c9", Via: "payment method", Value: "fp"}}
		}, ReasonLinkedAccounts, SeverityHold, false},
		{"above limit", func(c *CustomerContext, w *Candidate) {
			w.AmountCents = 10_000_00
			for i := range c.PastRequests {
				c.PastRequests[i].AmountCents = 5_000_00
			}
		}, ReasonWithdrawalAboveLimit, SeverityHold, false},
		{"rapid", func(c *CustomerContext, _ *Candidate) {
			for _, hours := range []time.Duration{2, 5, 9} {
				c.PastRequests = append(
					c.PastRequests,
					PastRequest{AmountCents: 1000, RequestedAt: ago(hours * time.Hour)},
				)
			}
		}, ReasonRapidWithdrawals, SeverityHold, false},
		{
			"unusual amount",
			func(_ *CustomerContext, w *Candidate) { w.AmountCents = 60001 },
			ReasonUnusualAmount,
			SeverityHold,
			false,
		},
		{"bonus wagering incomplete", func(c *CustomerContext, _ *Candidate) {
			c.Bonuses = []db.Bonus{
				{
					ID:                    "bonus1",
					AmountCents:           5000,
					WageringRequiredCents: 50000,
					WageredCents:          10000,
					Status:                "active",
				},
			}
		}, ReasonBonusWageringIncomplete, SeverityHold, false},
		{"bonus status unknown", func(c *CustomerContext, _ *Candidate) {
			c.Bonuses = []db.Bonus{{ID: "bonus1", Status: "paused"}}
		}, ReasonUnrecognizedState, SeverityHold, true},
		{"open risk alert", func(c *CustomerContext, _ *Candidate) {
			c.Alerts = []db.RiskAlert{
				{ID: "alert1", Kind: "geolocation", Status: "open", CreatedAt: ago(day)},
			}
		}, ReasonOpenRiskAlert, SeverityHold, false},
		{"risk alert status unknown", func(c *CustomerContext, _ *Candidate) {
			c.Alerts = []db.RiskAlert{{ID: "alert1", Kind: "geolocation", Status: "escalated"}}
		}, ReasonUnrecognizedState, SeverityHold, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c, w := clean()
			test.plant(&c, &w)
			investigation := Investigate(c, w, BuiltInPolicy())

			var found *Reason
			for _, reason := range investigation.Reasons() {
				if reason.Code == test.want {
					found = &reason
				}
			}
			if found == nil {
				t.Fatalf("no %s reason; got %+v", test.want, investigation.Reasons())
			}
			if found.Severity != test.severity || found.Overridable == test.hard {
				t.Errorf("%s: severity %s overridable %v, want %s overridable %v",
					test.want, found.Severity, found.Overridable, test.severity, !test.hard)
			}
			if investigation.Recommendation == domain.RecommendApprove {
				t.Fatal("recommended approve with a planted fault: a false approval")
			}
		})
	}
}

func TestSARFlagsOnlyItsPatterns(t *testing.T) {
	c, w := clean()
	c.Deposits[1].Status = "charged_back"
	c.Links = []Link{{CustomerID: "c9", Via: "device", Value: "dev"}}
	got := Investigate(c, w, BuiltInPolicy()).SARReasons()
	want := []string{"deposit_charged_back", "linked_accounts"}
	if !slices.Equal(got, want) {
		t.Fatalf("SAR reasons = %v, want %v", got, want)
	}

	c, w = clean()
	c.Customer.KycStatus = "pending"
	if got := Investigate(c, w, BuiltInPolicy()).SARReasons(); len(got) != 0 {
		t.Fatalf("KYC pending is not a SAR pattern, got %v", got)
	}
}

func TestOnlyDepositsSinceTheLastPayoutFundTheBalance(t *testing.T) {
	c, w := clean()
	c.Deposits[0].Status = "charged_back" // 100 days ago, before the last payout 40 days ago.
	result := sourceOfFunds(c, w, BuiltInPolicy())
	if result.Outcome != OutcomePass {
		t.Fatalf("a deposit already paid out should not block: %v", codes(result))
	}
}

func TestNameMatchIgnoresOrderCaseAndAccents(t *testing.T) {
	for _, name := range []string{"Lovelace, Ada", "ADA LOVELACE", "Ádá Lovelace"} {
		c, w := clean()
		c.PayoutMethod.HolderName = name
		if result := nameMatch(c, w, BuiltInPolicy()); result.Outcome != OutcomePass {
			t.Errorf("%q should match %q: %v", name, c.Customer.FullName, codes(result))
		}
	}
	for _, name := range []string{"Ada A. Lovelace", "Ada", ""} {
		c, w := clean()
		c.PayoutMethod.HolderName = name
		if result := nameMatch(c, w, BuiltInPolicy()); result.Outcome == OutcomePass {
			t.Errorf("%q should not match %q", name, c.Customer.FullName)
		}
	}
}

func TestVerifiedTrustAccountPasses(t *testing.T) {
	c, w := clean()
	c.PayoutMethod.HolderName, c.PayoutMethod.HolderType = "Lovelace Family Trust", "trust"
	if result := nameMatch(c, w, BuiltInPolicy()); result.Outcome != OutcomePass {
		t.Fatalf("verified trust should pass: %v", codes(result))
	}
}

func TestStructuringCountsWithdrawalsJustUnderTheLimit(t *testing.T) {
	c, w := clean()
	for i := range c.PastRequests {
		c.PastRequests[i].AmountCents = 5_000_00
	}
	for _, days := range []time.Duration{3, 5} {
		paidAt := ago(days * day).Add(time.Hour)
		c.PastRequests = append(
			c.PastRequests,
			PastRequest{AmountCents: 9_500_00, RequestedAt: ago(days * day), PaidAt: &paidAt},
		)
	}
	w.AmountCents = 9_600_00
	if got := codes(velocity(c, w, BuiltInPolicy())); !slices.Contains(got, ReasonPossibleStructuring) {
		t.Fatalf("want possible_structuring, got %v", got)
	}
}

func TestUSDFormatsWithIntegerMath(t *testing.T) {
	for cents, want := range map[int64]string{0: "$0.00", 5: "$0.05", 12345: "$123.45", 123456789: "$1,234,567.89", -150: "-$1.50"} {
		if got := usd(cents); got != want {
			t.Errorf("usd(%d) = %s, want %s", cents, got, want)
		}
	}
}
