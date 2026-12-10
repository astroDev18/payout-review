package rules

import (
	"encoding/json"
	"testing"

	"payoutreview/internal/investigation"
)

// The built-in thresholds sit inside every field's bounds, and survive a round trip unchanged.
func TestTheBuiltInPolicyIsWithinBoundsAndRoundTrips(t *testing.T) {
	builtIn := investigation.BuiltInPolicy()
	raw := map[string]json.RawMessage{}
	for name, value := range ThresholdsOf(builtIn) {
		encoded, _ := json.Marshal(value)
		raw[name] = encoded
	}
	parsed, err := ParseThresholds(raw, builtIn.Version)
	if err != nil {
		t.Fatalf("the built-in set doesn't parse: %v", err)
	}
	if parsed != builtIn {
		t.Fatalf("round trip changed the policy:\n%+v\n%+v", parsed, builtIn)
	}
}

func TestSplitSOPUsesHeadingsOrParagraphs(t *testing.T) {
	sections := SplitSOP("# One\nfirst\n\nmore\nTwo:\nsecond")
	if len(sections) != 2 || sections[0].Heading != "One" || sections[1].Heading != "Two" || sections[1].Text != "second" {
		t.Fatalf("headings: %+v", sections)
	}
	paragraphs := SplitSOP("first paragraph.\n\nsecond paragraph.")
	if len(paragraphs) != 2 || paragraphs[1].Index != 1 || paragraphs[1].Text != "second paragraph." {
		t.Fatalf("paragraphs: %+v", paragraphs)
	}
}
