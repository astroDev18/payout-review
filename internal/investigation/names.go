package investigation

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// nameTokens turns "Smith, José" into [jose smith]: accents, case, punctuation and word order
// are ignored.
func nameTokens(name string) []string {
	stripAccents := transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn)))
	plain, _, err := transform.String(stripAccents, name)
	if err != nil {
		plain = name
	}
	words := strings.FieldsFunc(strings.ToLower(plain), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	slices.Sort(words)
	return slices.Compact(words)
}

// namesMatch is exact token equality: nicknames and middle initials go to a human, never a
// fuzzy score that nobody could defend in a dispute.
func namesMatch(a, b string) bool {
	tokens := nameTokens(a)
	return len(tokens) > 0 && slices.Equal(tokens, nameTokens(b))
}

// NamesMatch is namesMatch for other packages (alert enrichment), so both judge names the same.
func NamesMatch(a, b string) bool { return namesMatch(a, b) }
