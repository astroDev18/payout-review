package backtest

import (
	"testing"
	"time"

	"payoutreview/internal/domain"
	"payoutreview/internal/rules"
)

func TestAmountsAreParsedExactlyOrRefused(t *testing.T) {
	good := map[string]int64{
		"$1,234.50": 123450, "1234.5": 123450, "$ 80": 8000, "0.01": 1, "12,345,678.90": 1234567890, " 7 ": 700,
	}
	for raw, want := range good {
		if got, code, _ := parseAmount(raw, "dollars"); code != "" || got != want {
			t.Errorf("%q: got %d (%s), want %d", raw, got, code, want)
		}
	}
	for _, raw := range []string{"12.345", "1,23", "1,2345", "-5", "1e3", "$-5", "", "0", "0.00", "12.", ".5", "USD 5", "5$", "1,000,00"} {
		if got, code, _ := parseAmount(raw, "dollars"); code == "" {
			t.Errorf("%q was accepted as %d; want it refused, never rounded", raw, got)
		}
	}
	if got, code, _ := parseAmount("12550", "cents"); code != "" || got != 12550 {
		t.Errorf("cents: %d %s", got, code)
	}
	for _, raw := range []string{"125.50", "$125", "1,000"} {
		if _, code, _ := parseAmount(raw, "cents"); code == "" {
			t.Errorf("cents %q was accepted", raw)
		}
	}
}

func TestDatesAreReadOnlyInTheStatedFormat(t *testing.T) {
	chicago, _ := time.LoadLocation("America/Chicago")
	cases := []struct {
		raw, format string
		location    *time.Location
		want        time.Time
		code        string
	}{
		{"2026-10-04T14:30:00-05:00", "rfc3339", nil, time.Date(2026, 10, 4, 19, 30, 0, 0, time.UTC), ""},
		{"2026-10-04 14:30:00", "rfc3339", nil, time.Time{}, "invalid_date"}, // No offset: not guessed.
		{"2026-10-04 14:30", "iso_local", chicago, time.Date(2026, 10, 4, 19, 30, 0, 0, time.UTC), ""},
		{"10/4/2026 14:30", "us_24h", chicago, time.Date(2026, 10, 4, 19, 30, 0, 0, time.UTC), ""},
		{"10/04/2026 2:30 PM", "us_12h", chicago, time.Date(2026, 10, 4, 19, 30, 0, 0, time.UTC), ""},
		{"4/10/2026 14:30", "iso_local", chicago, time.Time{}, "invalid_date"}, // Day-first isn't ISO.
		{"1791228600", "unix_seconds", nil, time.Unix(1791228600, 0).UTC(), ""},
		{"11/1/2026 1:30", "us_24h", chicago, time.Time{}, "ambiguous_time"},
		{"3/8/2026 2:30", "us_24h", chicago, time.Time{}, "nonexistent_time"},
	}
	for _, c := range cases {
		got, code, _ := parseTime(c.raw, c.format, c.location)
		if code != c.code || !got.Equal(c.want) {
			t.Errorf("%s as %s: got %s %q, want %s %q", c.raw, c.format, got, code, c.want, c.code)
		}
	}
}

func TestAutoClearStopsAtThePolicyCaps(t *testing.T) {
	day := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	outcome := func(cents int64, at time.Time, decision domain.Recommendation) Outcome {
		return Outcome{Row: Row{AmountCents: cents, RequestedAt: at, Decision: decision},
			Comparison: "agree", Recommendation: domain.RecommendApprove}
	}
	outcomes := []Outcome{
		outcome(40000, day, domain.RecommendApprove),
		outcome(90000, day.Add(time.Hour), domain.RecommendApprove), // Over the $500 per-case cap.
		outcome(40000, day.Add(2*time.Hour), domain.RecommendApprove),
		outcome(40000, day.Add(3*time.Hour), domain.RecommendApprove), // The day's $1,000 is used up.
		outcome(40000, day.Add(24*time.Hour), domain.RecommendReject), // A new day, but a person rejected it.
		{Row: Row{AmountCents: 100, RequestedAt: day}, Comparison: "stricter", Recommendation: domain.RecommendHold},
	}
	w := workload(outcomes, 6, 10, rules.Autonomy{AutoClearMaxCents: 50000, AutoClearDailyCents: 100000})
	if w.WouldClear != 3 || w.ClearedAgreed != 2 || w.ClearedLooser != 1 || w.OverCap != 2 || w.NeedsPerson != 3 {
		t.Fatalf("workload: %+v", w)
	}
	if w.HoursSaved != "0.3" { // 2 cases × 10 minutes.
		t.Fatalf("hours saved %s", w.HoursSaved)
	}
	if !outcomes[0].WouldClear || outcomes[1].WouldClear || outcomes[3].WouldClear {
		t.Fatalf("the wrong rows cleared: %+v", outcomes)
	}

	// Each cap alone: the per-case cap with no daily cap, then the daily cap with no per-case cap.
	alone := []Outcome{outcome(90000, day, domain.RecommendApprove)}
	if w := workload(alone, 1, 10, rules.Autonomy{AutoClearMaxCents: 50000}); w.OverCap != 1 {
		t.Fatalf("per-case cap alone: %+v", w)
	}
	alone = []Outcome{outcome(60000, day, domain.RecommendApprove), outcome(60000, day.Add(time.Hour), domain.RecommendApprove)}
	if w := workload(alone, 2, 10, rules.Autonomy{AutoClearDailyCents: 100000}); w.OverCap != 1 || w.WouldClear != 1 {
		t.Fatalf("daily cap alone: %+v", w)
	}
}
