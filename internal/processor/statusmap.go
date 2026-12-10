package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// Canonical is what a processor's word means here. A word maps to one of these or to nothing:
// nothing is an unknown status, which is recorded and blocks the case until a person maps it.
type Canonical string

const (
	PayoutReceived     Canonical = "payout_received"
	PayoutPaid         Canonical = "payout_paid"
	PayoutFailed       Canonical = "payout_failed"
	DepositPending     Canonical = "deposit_pending"
	DepositSettled     Canonical = "deposit_settled"
	DepositDeclined    Canonical = "deposit_declined"
	DepositReturned    Canonical = "deposit_returned"
	DepositChargedBack Canonical = "deposit_charged_back"
	ChargebackReversed Canonical = "chargeback_reversed"
)

// Canonicals lists each kind's meanings, in the order people read them.
var Canonicals = map[Kind][]Canonical{
	KindPayout:  {PayoutReceived, PayoutPaid, PayoutFailed},
	KindDeposit: {DepositPending, DepositSettled, DepositDeclined, DepositReturned, DepositChargedBack, ChargebackReversed},
}

// providerWords is what each payout meaning moves a withdrawal to, in provider.Receive's terms.
var providerWords = map[Canonical]string{PayoutReceived: "received", PayoutPaid: "paid", PayoutFailed: "failed"}

// StatusMap is an adapter's words, per kind, normalized to lower case.
type StatusMap map[Kind]map[string]Canonical

func (m StatusMap) clone() StatusMap {
	out := StatusMap{}
	for kind, words := range m {
		out[kind] = maps.Clone(words)
	}
	return out
}

// Meaning is what word means for kind, or false when the map doesn't have it.
func (m StatusMap) Meaning(kind Kind, word string) (Canonical, bool) {
	meaning, ok := m[kind][normalizeWord(word)]
	return meaning, ok
}

// Words lists the mapped words of a kind, sorted, for people.
func (m StatusMap) Words(kind Kind) []string {
	words := slices.Collect(maps.Keys(m[kind]))
	sort.Strings(words)
	return words
}

// CurrentMap is the adapter's newest published map, or its built-in one (version 0).
type CurrentMap struct {
	Adapter  string    `json:"adapter"`
	Version  int32     `json:"version"`
	Statuses StatusMap `json:"statuses"`
}

func Current(ctx context.Context, q *db.Queries, adapter Adapter) (CurrentMap, error) {
	row, err := store.Optional(q.LatestStatusMap(ctx, adapter.Info().Name))
	if err != nil {
		return CurrentMap{}, err
	}
	if row == nil {
		return CurrentMap{Adapter: adapter.Info().Name, Version: 0, Statuses: adapter.BuiltIn()}, nil
	}
	var statuses StatusMap
	if err := json.Unmarshal(row.Statuses, &statuses); err != nil {
		return CurrentMap{}, fmt.Errorf("read %s status map v%d: %w", row.Adapter, row.Version, err)
	}
	return CurrentMap{Adapter: row.Adapter, Version: row.Version, Statuses: statuses}, nil
}

// MapChange is a person adding words to an adapter's map. Words are only ever added: a word
// already mapped keeps its meaning, because facts were applied under it.
type MapChange struct {
	BasedOnVersion int32                         `json:"based_on_version"`
	Add            map[Kind]map[string]Canonical `json:"add"`
	Note           string                        `json:"note"`
}

func (c MapChange) problems(current CurrentMap) []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if c.BasedOnVersion != current.Version {
		return []domain.Problem{{Field: "based_on_version", Code: "stale_status_map",
			Message: fmt.Sprintf("Version %d is in force now; reload and re-apply.", current.Version)}}
	}
	if trimmed := len(c.Note); trimmed == 0 || trimmed > 2000 || c.Note == " " {
		add("note", "note_required", "Say why, in up to 2000 characters.")
	}
	words := 0
	for kind, entries := range c.Add {
		allowed, ok := Canonicals[kind]
		if !ok {
			add("add."+string(kind), "invalid_kind", "deposit or payout.")
			continue
		}
		for word, meaning := range entries {
			words++
			field := fmt.Sprintf("add.%s.%s", kind, word)
			switch {
			case normalizeWord(word) == "" || len(word) > 128:
				add(field, "invalid_word", "A word of 1 to 128 characters.")
			case !slices.Contains(allowed, meaning):
				add(field, "invalid_meaning", fmt.Sprintf("%q isn't a %s meaning.", meaning, kind))
			}
			if existing, ok := current.Statuses.Meaning(kind, word); ok {
				add(field, "word_already_mapped",
					fmt.Sprintf("%q already means %s; a mapped word keeps its meaning.", word, existing))
			}
		}
	}
	if words == 0 {
		add("add", "nothing_to_add", "Add at least one word.")
	}
	return problems
}

// errStaleMap is a publish that lost a race to another publish of the same version.
var errStaleMap = errors.New("stale status map")

func publishMap(ctx context.Context, q *db.Queries, current CurrentMap, change MapChange, by string, now time.Time) (db.ProcessorStatusMap, StatusMap, error) {
	next := current.Statuses.clone()
	for kind, entries := range change.Add {
		if next[kind] == nil {
			next[kind] = map[string]Canonical{}
		}
		for word, meaning := range entries {
			next[kind][normalizeWord(word)] = meaning
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return db.ProcessorStatusMap{}, nil, err
	}
	row, err := q.InsertStatusMap(ctx, db.InsertStatusMapParams{
		Adapter: current.Adapter, Version: current.Version + 1, Statuses: encoded,
		Note: change.Note, PublishedBy: by, PublishedAt: now,
	})
	if isUniqueViolation(err) {
		return db.ProcessorStatusMap{}, nil, errStaleMap
	}
	return row, next, err
}
