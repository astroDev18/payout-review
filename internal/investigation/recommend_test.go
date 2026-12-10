package investigation

import (
	"context"
	"errors"
	"testing"

	"payoutreview/internal/domain"
)

func TestRecommendApprovesOnlyWhenEveryCheckPassed(t *testing.T) {
	c, w := clean()
	results := Investigate(c, w, BuiltInPolicy()).Results
	if Recommend(results) != domain.RecommendApprove {
		t.Fatal("baseline should approve")
	}
	// A missing check, or an outcome we don't recognize, is never an approve.
	if got := Recommend(results[1:]); got != domain.RecommendHold {
		t.Errorf("missing a check: %s, want hold", got)
	}
	tampered := append([]CheckResult{}, results...)
	tampered[0].Outcome = "maybe"
	if got := Recommend(tampered); got != domain.RecommendHold {
		t.Errorf("unknown outcome: %s, want hold", got)
	}
	if got := Recommend(nil); got != domain.RecommendHold {
		t.Errorf("no results: %s, want hold", got)
	}
	// A hold anywhere blocks approval, even when the same check also reported a pass.
	held := newResult(CheckVelocity, []Reason{hold(ReasonRapidWithdrawals, "x")}, Evidence{})
	if got := Recommend(append(append([]CheckResult{}, results...), held)); got != domain.RecommendHold {
		t.Errorf("a duplicate holding result: %s, want hold", got)
	}
}

func TestRejectOutranksHold(t *testing.T) {
	c, w := clean()
	c.Customer.KycStatus = "pending"      // hold
	c.Deposits[1].Status = "charged_back" // reject
	if got := Investigate(c, w, BuiltInPolicy()).Recommendation; got != domain.RecommendReject {
		t.Fatalf("got %s, want reject", got)
	}
}

func TestPanickingCheckIsAHardStop(t *testing.T) {
	c, w := clean()
	broken := namedCheck{
		CheckVelocity,
		func(CustomerContext, Candidate, Policy) CheckResult { panic("index out of range") },
	}
	result := runSafely(broken, c, w, BuiltInPolicy())
	if result.Outcome != OutcomeHold || len(result.Reasons) != 1 ||
		result.Reasons[0].Code != ReasonCheckFailedToRun || result.Reasons[0].Overridable {
		t.Fatalf("a panicking check must be a non-overridable hold, got %+v", result)
	}
}

type failingNarrator struct{ panics bool }

func (n failingNarrator) Narrate(context.Context, Investigation) (string, error) {
	if n.panics {
		panic("model timeout")
	}
	return "", errors.New("model unavailable")
}

func TestNarratorFailureNeverChangesTheOutcome(t *testing.T) {
	c, w := clean()
	c.Customer.KycStatus = "pending"
	investigation := Investigate(c, w, BuiltInPolicy())
	for _, narrator := range []Narrator{failingNarrator{}, failingNarrator{panics: true}} {
		if narrative := narrateSafely(context.Background(), narrator, investigation); narrative != nil {
			t.Errorf("failed narrator produced %q", *narrative)
		}
	}
	if investigation.Recommendation != domain.RecommendHold {
		t.Fatalf("recommendation changed to %s", investigation.Recommendation)
	}
}

func TestSameFindingsIgnoresEvidenceButNotReasons(t *testing.T) {
	c, w := clean()
	before := Investigate(c, w, BuiltInPolicy()).Results
	c.Bets[0].StakeCents = 7000 // Evidence moves; no check's outcome does.
	c.Ledger[2].AmountCents = -7000
	c.Customer.BalanceCents -= 2000
	if !SameFindings(before, Investigate(c, w, BuiltInPolicy()).Results) {
		t.Fatal("changed evidence with the same reasons should count as the same findings")
	}
	c.Customer.KycStatus = "pending"
	if SameFindings(before, Investigate(c, w, BuiltInPolicy()).Results) {
		t.Fatal("a new reason must count as changed findings")
	}
}
