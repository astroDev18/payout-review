package processor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/domain"
)

var (
	now    = time.Date(2026, 11, 25, 15, 0, 0, 0, time.UTC)
	keyA   = []byte("adapter-test-key-a-that-is-long-enough!!")
	keyB   = []byte("adapter-test-key-b-that-is-long-enough!!")
	sample = Item{
		EventID: "evt-1", Kind: KindDeposit, ItemRef: "cb-1", TransactionID: "tx-1", Reference: "dep-1",
		Status: "x", AmountCents: 2550, ReasonCode: "R10", OccurredAt: now.Add(-time.Hour),
	}
)

// withStatus gives the sample the adapter's own word for a chargeback.
func withStatus(a Adapter, meaning Canonical) Item {
	item := sample
	for word, m := range a.BuiltIn()[KindDeposit] {
		if m == meaning {
			item.Status = word
		}
	}
	if item.ItemRef == "" || (a.(spec).itemRefIsTransaction && a.(spec).webhook.ItemRef == "") {
		item.ItemRef = item.TransactionID
	}
	return item
}

// Every adapter reads back exactly what it built: the round trip is what the demo and the eval
// rely on to speak each processor's format.
func TestEveryAdapterReadsWhatItBuilds(t *testing.T) {
	for _, a := range All() {
		t.Run(a.Info().Name, func(t *testing.T) {
			item := withStatus(a, DepositSettled) // Every adapter has one; Aeropay's has no chargeback word.
			body, header, err := a.Build(item, keyA, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Verify(header, body, [][]byte{keyA}, now); err != nil {
				t.Fatalf("own signature refused: %v", err)
			}
			items, err := a.ParseWebhook(header, body)
			if err != nil {
				t.Fatal(err)
			}
			got := items[0]
			if got.Kind != item.Kind || got.ItemRef != item.ItemRef || got.TransactionID != item.TransactionID ||
				got.Status != item.Status || got.AmountCents != 2550 || !got.OccurredAt.Equal(item.OccurredAt) {
				t.Fatalf("round trip: got %+v, want %+v", got, item)
			}
			if meaning, ok := a.BuiltIn().Meaning(KindDeposit, got.Status); !ok || meaning != DepositSettled {
				t.Fatalf("%q means %q", got.Status, meaning)
			}
		})
	}
}

func TestEveryAdapterRefusesAWrongKeyAndATamperedBody(t *testing.T) {
	for _, a := range All() {
		t.Run(a.Info().Name, func(t *testing.T) {
			body, header, err := a.Build(withStatus(a, DepositSettled), keyA, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Verify(header, body, [][]byte{keyB}, now); !errors.Is(err, ErrSignature) {
				t.Fatalf("wrong key accepted: %v", err)
			}
			tampered := []byte(strings.Replace(string(body), "25", "95", 1))
			if err := a.Verify(header, tampered, [][]byte{keyA}, now); !errors.Is(err, ErrSignature) {
				t.Fatalf("tampered body accepted: %v", err)
			}
			if err := a.Verify(header, body, nil, now); !errors.Is(err, ErrSignature) {
				t.Fatalf("no keys accepted: %v", err)
			}
		})
	}
}

// While a key rotates, both the old and the new key verify; once the old one is dropped, only
// the new one does.
func TestKeyRotationAcceptsEitherKeyUntilTheOldIsDropped(t *testing.T) {
	a, _ := Lookup(domain.ProcessorSimulator)
	body, header, _ := a.Build(withStatus(a, DepositSettled), keyA, now)
	if err := a.Verify(header, body, [][]byte{keyB, keyA}, now); err != nil {
		t.Fatalf("old key refused during rotation: %v", err)
	}
	if err := a.Verify(header, body, [][]byte{keyB}, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("old key accepted after rotation: %v", err)
	}
}

// A captured, correctly signed webhook replayed later is refused by the adapters that sign a
// timestamp. (Replays inside the window are caught by the event ID instead.)
func TestAStaleTimestampIsRefused(t *testing.T) {
	for _, name := range []string{domain.ProcessorSimulator, domain.ProcessorPayNearMeExample} {
		a, _ := Lookup(name)
		body, header, _ := a.Build(withStatus(a, DepositSettled), keyA, now.Add(-time.Hour))
		if err := a.Verify(header, body, [][]byte{keyA}, now); !errors.Is(err, ErrSignature) {
			t.Fatalf("%s: an hour-old signature was accepted: %v", name, err)
		}
		future, futureHeader, _ := a.Build(withStatus(a, DepositSettled), keyA, now.Add(time.Hour))
		if err := a.Verify(futureHeader, future, [][]byte{keyA}, now); !errors.Is(err, ErrSignature) {
			t.Fatalf("%s: a signature from the future was accepted: %v", name, err)
		}
	}
}

// The report states dollars; an amount is read exactly, never rounded, and a fraction of a cent
// is refused rather than guessed.
func TestReportAmountsAreExact(t *testing.T) {
	a, _ := Lookup(domain.ProcessorGeneric)
	header := strings.Join(a.Info().ReportColumns, ",")
	csv := header + "\n" +
		"cb-1,deposit,tx-1,dep-1,charged_back,25.50,R10,2026-11-25T14:00:00Z,\n" +
		"cb-2,deposit,tx-2,dep-2,charged_back,10.005,R10,2026-11-25T14:00:00Z,\n" +
		"cb-3,deposit,tx-3,dep-3,charged_back,1,R10,2026-11-25T14:00:00Z,\n"
	items, problems, err := a.ParseReport([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].AmountCents != 2550 || items[1].AmountCents != 100 {
		t.Fatalf("items %+v", items)
	}
	if len(problems) != 1 || problems[0].Row != 3 || problems[0].Code != "invalid_amount" {
		t.Fatalf("problems %+v", problems)
	}
}

func TestAReportMissingAColumnIsRefusedWhole(t *testing.T) {
	a, _ := Lookup(domain.ProcessorAeropayExample)
	_, _, err := a.ParseReport([]byte("Transaction ID,Status\ntx-1,returned\n"))
	var invalid *domain.Error
	if !errors.As(err, &invalid) || invalid.Problems[0].Code != "missing_columns" {
		t.Fatalf("got %v", err)
	}
}

// An unknown word is not in any map: nothing is guessed, and the deliberately unmapped
// "refunded" stays unmapped.
func TestUnknownWordsHaveNoMeaning(t *testing.T) {
	a, _ := Lookup(domain.ProcessorAeropayExample)
	for _, word := range []string{"refunded", "SETTLED_PENDING_REVIEW", ""} {
		if meaning, ok := a.BuiltIn().Meaning(KindDeposit, word); ok {
			t.Fatalf("%q mapped to %q", word, meaning)
		}
	}
}

func TestAMapChangeOnlyAddsWords(t *testing.T) {
	a, _ := Lookup(domain.ProcessorSimulator)
	current := CurrentMap{Adapter: a.Info().Name, Version: 0, Statuses: a.BuiltIn()}
	change := MapChange{BasedOnVersion: 0, Note: "Processor says CB_LOST is a lost dispute.",
		Add: map[Kind]map[string]Canonical{KindDeposit: {"cb_open": DepositSettled}}}
	if problems := change.problems(current); len(problems) != 1 || problems[0].Code != "word_already_mapped" {
		t.Fatalf("remapping a word: %+v", problems)
	}
	change.Add = map[Kind]map[string]Canonical{KindDeposit: {"CB_LOST": "approve_it"}}
	if problems := change.problems(current); len(problems) != 1 || problems[0].Code != "invalid_meaning" {
		t.Fatalf("an invented meaning: %+v", problems)
	}
	change.BasedOnVersion = 3
	if problems := change.problems(current); problems[0].Code != "stale_status_map" {
		t.Fatalf("stale version: %+v", problems)
	}
}

// A drafted claim that cites nothing real is dropped, and a suggestion outside the meanings a
// person could publish is removed: the draft can't smuggle in a mapping.
func TestDraftsKeepOnlyWhatTheEvidenceSupports(t *testing.T) {
	evidence := Evidence{Rows: []EvidenceRow{{Record: "deposit:dep-1"}}}
	draft := Checked(Draft{
		Summary: "s",
		Claims: []Claim{
			{Text: "First seen yesterday.", Record: "first_seen"},
			{Text: "It means settled.", Record: "the processor's website"},
			{Text: "dep-1 was settled before.", Record: "deposit:dep-1"},
		},
		Suggestion: &Suggested{Kind: KindDeposit, Meaning: "approve_withdrawals"},
	}, evidence)
	if len(draft.Claims) != 2 || draft.Dropped != 1 || draft.Suggestion != nil {
		t.Fatalf("checked draft %+v", draft)
	}
	if empty := Checked(Draft{Summary: "s", Claims: []Claim{{Text: "x", Record: "nope"}}}, evidence); empty.Summary != "" {
		t.Fatalf("a summary with no supported claim was kept: %+v", empty)
	}
}

// The two shaped-after adapters say plainly that they are examples from public documentation.
func TestTheExamplesAreLabelledAsExamples(t *testing.T) {
	for _, name := range []string{domain.ProcessorAeropayExample, domain.ProcessorPayNearMeExample} {
		a, _ := Lookup(name)
		info := a.Info()
		if !info.Example || !strings.Contains(info.Basis, "not a partnership") || len(info.Sources) == 0 {
			t.Fatalf("%s: %+v", name, info)
		}
	}
	for _, name := range []string{domain.ProcessorGeneric, domain.ProcessorSimulator} {
		if a, _ := Lookup(name); a.Info().Example {
			t.Fatalf("%s labelled an example", name)
		}
	}
}
