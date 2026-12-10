package rules

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
)

const (
	MaxSOPBytes    = 200_000
	maxSections    = 200
	excerptLimit   = MaxProcedureField
	headingMaxRune = 80
)

// Section is one part of an SOP: a heading and the text under it.
type Section struct {
	Index   int    `json:"index"`
	Heading string `json:"heading"`
	Text    string `json:"text"`
}

// Match is a suggester's claim that a section is about a reason code.
type Match struct {
	SectionIndex int                      `json:"section_index"`
	ReasonCode   investigation.ReasonCode `json:"reason_code"`
	Why          string                   `json:"why"`
}

// Suggester proposes which section fits which reason code. Its output is only ever a suggestion:
// a person confirms each one by publishing a procedure, which records the suggester's name.
type Suggester interface {
	Name() string
	Suggest(ctx context.Context, sections []Section) ([]Match, error)
}

// Suggestion is one section as the person sees it: the excerpt, and the mapping proposed, if any.
type Suggestion struct {
	SectionIndex int     `json:"section_index"`
	Heading      string  `json:"heading"`
	Excerpt      string  `json:"excerpt"`
	ReasonCode   *string `json:"reason_code"`
	Title        *string `json:"title"`
	Why          *string `json:"why"`
}

type SOPSuggestions struct {
	SuggestedBy string       `json:"suggested_by"` // The suggester whose matches these are.
	Notice      *string      `json:"notice"`       // Set when the model was unavailable.
	Sections    []Suggestion `json:"sections"`
	Matched     int          `json:"matched"`
}

// SplitSOP cuts text into sections at Markdown headings, or at short lines ending in a colon.
// Text with neither becomes one section per paragraph.
func SplitSOP(text string) []Section {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var sections []Section
	var heading string
	var body []string
	flush := func() {
		content := strings.TrimSpace(strings.Join(body, "\n"))
		if content != "" || heading != "" {
			sections = append(sections, Section{Heading: heading, Text: content})
		}
		heading, body = "", nil
	}
	headings := 0
	for _, line := range lines {
		if h, ok := headingOf(line); ok {
			flush()
			heading = h
			headings++
			continue
		}
		body = append(body, line)
	}
	flush()
	if headings == 0 {
		sections = nil
		for _, paragraph := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
			if p := strings.TrimSpace(paragraph); p != "" {
				sections = append(sections, Section{Text: p})
			}
		}
	}
	if len(sections) > maxSections {
		sections = sections[:maxSections]
	}
	for i := range sections {
		sections[i].Index = i
	}
	return sections
}

func headingOf(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") {
		return strings.TrimSpace(strings.TrimLeft(trimmed, "#")), true
	}
	if strings.HasSuffix(trimmed, ":") && utf8.RuneCountInString(trimmed) <= headingMaxRune &&
		!strings.Contains(strings.TrimSuffix(trimmed, ":"), ". ") {
		return strings.TrimSpace(strings.TrimSuffix(trimmed, ":")), true
	}
	return "", false
}

// KeywordSuggester matches sections to reason codes by the catalog's keywords. It needs no
// model, so SOP import keeps working when the model is down; it skips sections it can't place.
type KeywordSuggester struct{}

func (KeywordSuggester) Name() string { return "keyword-matcher" }

func (KeywordSuggester) Suggest(_ context.Context, sections []Section) ([]Match, error) {
	var matches []Match
	for _, section := range sections {
		text := strings.ToLower(section.Heading + "\n" + section.Text)
		best, bestHits, tied := investigation.ReasonInfo{}, 0, false
		var bestWords []string
		for _, info := range investigation.Catalog {
			var words []string
			for _, keyword := range info.Keywords {
				if strings.Contains(text, keyword) {
					words = append(words, keyword)
				}
			}
			switch {
			case len(words) > bestHits:
				best, bestHits, bestWords, tied = info, len(words), words, false
			case len(words) == bestHits && bestHits > 0:
				tied = true
			}
		}
		if bestHits == 0 || tied {
			continue // Nothing, or two reasons equally likely: leave it for the person.
		}
		matches = append(matches, Match{
			SectionIndex: section.Index, ReasonCode: best.Code,
			Why: "Mentions " + quoteAll(bestWords) + ".",
		})
	}
	return matches, nil
}

func quoteAll(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = fmt.Sprintf("%q", w)
	}
	return strings.Join(quoted, ", ")
}

// SuggestSOP splits the text and asks the suggester to place each section. If the suggester
// fails, the keyword matcher stands in, so an outage never blocks anyone. Matches naming an
// unknown reason code or section are dropped: a suggester can't invent a reason.
func SuggestSOP(ctx context.Context, suggester Suggester, text string) (SOPSuggestions, error) {
	if strings.TrimSpace(text) == "" {
		return SOPSuggestions{}, domain.Invalid(domain.Problem{
			Field: "text", Code: "required", Message: "Paste the SOP text.",
		})
	}
	if len(text) > MaxSOPBytes {
		return SOPSuggestions{}, domain.Invalid(domain.Problem{
			Field: "text", Code: "too_long", Message: fmt.Sprintf("Send at most %d KB of text.", MaxSOPBytes/1000),
		})
	}
	sections := SplitSOP(text)
	result := SOPSuggestions{SuggestedBy: suggester.Name(), Sections: []Suggestion{}}
	matches, err := suggester.Suggest(ctx, sections)
	if err != nil {
		slog.Error("SOP suggester failed; using keyword matching", "suggester", suggester.Name(), "error", err)
		fallback := KeywordSuggester{}
		notice := "The model is unavailable, so these suggestions come from keyword matching."
		result.SuggestedBy, result.Notice = fallback.Name(), &notice
		if matches, err = fallback.Suggest(ctx, sections); err != nil {
			return SOPSuggestions{}, err
		}
	}
	byIndex := map[int]Match{}
	for _, m := range matches {
		if m.SectionIndex < 0 || m.SectionIndex >= len(sections) || !investigation.KnownReason(m.ReasonCode) {
			slog.Warn("dropped an SOP suggestion that names no real section or reason",
				"suggester", result.SuggestedBy, "section", m.SectionIndex, "reason", m.ReasonCode)
			continue
		}
		if _, taken := byIndex[m.SectionIndex]; !taken {
			byIndex[m.SectionIndex] = m
		}
	}
	for _, section := range sections {
		suggestion := Suggestion{
			SectionIndex: section.Index, Heading: section.Heading, Excerpt: truncate(section.Text, excerptLimit),
		}
		if m, ok := byIndex[section.Index]; ok {
			code, why := string(m.ReasonCode), m.Why
			title := titleOf(m.ReasonCode)
			suggestion.ReasonCode, suggestion.Title, suggestion.Why = &code, &title, &why
			result.Matched++
		}
		result.Sections = append(result.Sections, suggestion)
	}
	return result, nil
}

func titleOf(code investigation.ReasonCode) string {
	index := slices.IndexFunc(investigation.Catalog, func(i investigation.ReasonInfo) bool { return i.Code == code })
	return investigation.Catalog[index].Title
}

func truncate(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return strings.TrimSpace(string(runes[:limit-1])) + "…"
}
