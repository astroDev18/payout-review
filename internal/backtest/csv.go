// Package backtest scores an operator's past payouts, as their reviewers decided them, against
// today's checks. It reads an upload, judges each row on what was known at its request time, and
// returns a report. Nothing is stored: the file is discarded once the report is built.
package backtest

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"payoutreview/internal/domain"
)

const (
	MaxRows  = 50_000
	MaxBytes = 25 << 20 // 25 MB: comfortably more than 50,000 rows of the template.
	// Sample values shown per column in the mapping step.
	maxSamples        = 3
	maxDecisionValues = 50
)

// Fields the payout backtest reads. The operator says which of their columns holds each one.
var (
	requiredFields = []string{"withdrawal_id", "customer_id", "payout_method_id", "amount", "requested_at", "decision"}
	optionalFields = []string{"reviewer", "note"}
)

// DateFormats are the only formats accepted, each named, so a date is never guessed. A file in
// local time must also name its time zone.
var DateFormats = map[string]struct {
	layouts []string
	local   bool // Needs a time zone.
	example string
}{
	"rfc3339":      {[]string{time.RFC3339Nano}, false, "2026-10-04T14:30:00-05:00"},
	"iso_local":    {[]string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"}, true, "2026-10-04 14:30:00"},
	"us_24h":       {[]string{"1/2/2006 15:04:05", "1/2/2006 15:04"}, true, "10/4/2026 14:30"},
	"us_12h":       {[]string{"1/2/2006 3:04:05 PM", "1/2/2006 3:04 PM"}, true, "10/4/2026 2:30 PM"},
	"unix_seconds": {nil, false, "1791228600"},
}

// Options says how to read a file: which column holds what, what each decision word means, and
// how dates and amounts are written. Nothing here is inferred from the data.
type Options struct {
	Columns        map[string]string `json:"columns"`   // Field -> the file's header.
	Decisions      map[string]string `json:"decisions"` // The file's word -> approve, hold or reject.
	AmountUnit     string            `json:"amount_unit"`
	DateFormat     string            `json:"date_format"`
	TimeZone       string            `json:"time_zone"`
	MinutesPerCase float64           `json:"minutes_per_case"`
}

// RowProblem is one bad cell, by the line it's on in the file (the header is line 1).
type RowProblem struct {
	Row     int    `json:"row"`
	Column  string `json:"column"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Row is one payout as the operator's reviewer decided it.
type Row struct {
	Line           int
	WithdrawalID   string
	CustomerID     string
	PayoutMethodID string
	AmountCents    int64
	RequestedAt    time.Time
	Decision       domain.Recommendation
	RawDecision    string
	Reviewer       string
	Note           string
}

// table is a parsed CSV: the header and each record with the line it started on.
type table struct {
	header  []string
	records [][]string
	lines   []int
}

func readTable(data []byte) (table, error) {
	if len(data) > MaxBytes {
		return table{}, domain.Invalid(domain.Problem{
			Field: "file", Code: "file_too_large", Message: fmt.Sprintf("Send at most %d MB.", MaxBytes>>20),
		})
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}) // Excel's byte-order mark.
	if len(bytes.TrimSpace(data)) == 0 {
		return table{}, domain.Invalid(domain.Problem{Field: "file", Code: "empty_file", Message: "The file is empty."})
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1 // Ragged rows are reported per row, not as one failure.
	header, err := reader.Read()
	if err != nil {
		return table{}, notCSV(err)
	}
	t := table{header: make([]string, len(header))}
	seen := map[string]bool{}
	for i, name := range header {
		t.header[i] = strings.TrimSpace(name)
		key := strings.ToLower(t.header[i])
		if key == "" {
			return table{}, domain.Invalid(domain.Problem{
				Field: "file", Code: "blank_header", Message: fmt.Sprintf("Column %d has no header.", i+1),
			})
		}
		if seen[key] {
			return table{}, domain.Invalid(domain.Problem{
				Field: "file", Code: "duplicate_header", Message: fmt.Sprintf("Two columns are called %q.", t.header[i]),
			})
		}
		seen[key] = true
	}
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return table{}, notCSV(err)
		}
		if len(record) == 1 && strings.TrimSpace(record[0]) == "" {
			continue // A blank line.
		}
		if len(t.records) == MaxRows {
			return table{}, domain.Invalid(domain.Problem{
				Field: "file", Code: "too_many_rows", Message: fmt.Sprintf("Send at most %d rows per file.", MaxRows),
			})
		}
		line, _ := reader.FieldPos(0)
		t.records = append(t.records, record)
		t.lines = append(t.lines, line)
	}
	if len(t.records) == 0 {
		return table{}, domain.Invalid(domain.Problem{
			Field: "file", Code: "no_rows", Message: "The file has a header but no rows.",
		})
	}
	return t, nil
}

func notCSV(err error) error {
	message := "This isn't a readable CSV file."
	var parseErr *csv.ParseError
	if errors.As(err, &parseErr) {
		message = fmt.Sprintf("Line %d isn't valid CSV: %v.", parseErr.Line, parseErr.Err)
	}
	return domain.Invalid(domain.Problem{Field: "file", Code: "not_csv", Message: message})
}

// columnIndex maps each field to its column, refusing a mapping that names a missing header.
func (t table) columnIndex(columns map[string]string, required, optional []string) (map[string]int, []domain.Problem) {
	byName := map[string]int{}
	for i, name := range t.header {
		byName[strings.ToLower(name)] = i
	}
	index := map[string]int{}
	var problems []domain.Problem
	for field := range columns {
		if !slices.Contains(required, field) && !slices.Contains(optional, field) {
			problems = append(problems, domain.Problem{
				Field: "options.columns." + field, Code: "unknown_field",
				Message: "Use " + strings.Join(append(slices.Clone(required), optional...), ", ") + ".",
			})
		}
	}
	for _, field := range append(slices.Clone(required), optional...) {
		header, given := columns[field]
		if !given || strings.TrimSpace(header) == "" {
			if slices.Contains(required, field) {
				problems = append(problems, domain.Problem{
					Field: "options.columns." + field, Code: "column_required",
					Message: "Say which column holds this.",
				})
			}
			continue
		}
		i, ok := byName[strings.ToLower(strings.TrimSpace(header))]
		if !ok {
			problems = append(problems, domain.Problem{
				Field: "options.columns." + field, Code: "no_such_column",
				Message: fmt.Sprintf("The file has no column called %q.", header),
			})
			continue
		}
		index[field] = i
	}
	return index, problems
}

// parseOptions checks everything that doesn't depend on a row, so a bad mapping fails at once.
func parseOptions(o Options) (*time.Location, map[string]domain.Recommendation, []domain.Problem) {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: "options." + field, Code: code, Message: message})
	}
	if o.AmountUnit != "dollars" && o.AmountUnit != "cents" {
		add("amount_unit", "invalid_amount_unit", `Say whether amounts are in "dollars" or "cents".`)
	}
	format, known := DateFormats[o.DateFormat]
	var location *time.Location
	switch {
	case !known:
		add("date_format", "date_format_required", "Name the date format: "+strings.Join(DateFormatNames(), ", ")+".")
	case format.local && o.TimeZone == "":
		add("time_zone", "time_zone_required", "These dates have no offset, so name their time zone, e.g. America/New_York.")
	case !format.local && o.TimeZone != "":
		add("time_zone", "time_zone_not_used", "This format carries its own offset; leave the time zone out.")
	case format.local:
		var err error
		if location, err = time.LoadLocation(o.TimeZone); err != nil || o.TimeZone == "Local" {
			add("time_zone", "unknown_time_zone", "Use an IANA zone name, e.g. America/Chicago or UTC.")
		}
	}
	if !(o.MinutesPerCase > 0 && o.MinutesPerCase <= 480) {
		add("minutes_per_case", "minutes_required", "Enter your reviewers' minutes per case: more than 0, at most 480.")
	}
	decisions := map[string]domain.Recommendation{}
	if len(o.Decisions) == 0 {
		add("decisions", "decisions_required", "Map each decision word in the file to approve, hold or reject.")
	}
	for word, meaning := range o.Decisions {
		decision := domain.Recommendation(meaning)
		if decision != domain.RecommendApprove && decision != domain.RecommendHold && decision != domain.RecommendReject {
			add("decisions."+word, "invalid_decision", "Map it to approve, hold or reject.")
			continue
		}
		decisions[normalizeWord(word)] = decision
	}
	return location, decisions, problems
}

func DateFormatNames() []string {
	names := make([]string, 0, len(DateFormats))
	for name := range DateFormats {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func normalizeWord(word string) string { return strings.ToLower(strings.TrimSpace(word)) }

var (
	dollarPattern = regexp.MustCompile(`^\$?(\d{1,3}(?:,\d{3})+|\d+)(?:\.(\d{1,2}))?$`)
	centsPattern  = regexp.MustCompile(`^\d+$`)
)

// maxCents keeps parsed amounts far from int64 overflow: a billion dollars.
const maxCents = 100_000_000_000

// parseAmount turns "$1,234.50" into 123450. It refuses rather than round: three decimals, a
// misplaced comma or a minus sign is an error, never a nearby number.
func parseAmount(raw, unit string) (int64, string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, "amount_required", "Enter an amount."
	}
	var cents int64
	if unit == "cents" {
		if !centsPattern.MatchString(value) || len(value) > 13 {
			return 0, "invalid_amount", "Whole cents, digits only, e.g. 12550."
		}
		cents, _ = strconv.ParseInt(value, 10, 64)
	} else {
		match := dollarPattern.FindStringSubmatch(strings.ReplaceAll(value, "$ ", "$"))
		if match == nil || len(match[1]) > 14 {
			return 0, "invalid_amount", "Dollars with at most 2 decimals, e.g. 1,234.50 or $1234.5. Nothing is rounded."
		}
		whole, _ := strconv.ParseInt(strings.ReplaceAll(match[1], ",", ""), 10, 64)
		fraction := match[2]
		for len(fraction) < 2 {
			fraction += "0"
		}
		part, _ := strconv.ParseInt(fraction, 10, 64)
		cents = whole*100 + part
	}
	if cents <= 0 || cents > maxCents {
		return 0, "invalid_amount", "The amount must be more than zero and at most $1,000,000,000."
	}
	return cents, "", ""
}

// parseTime reads a date in exactly the stated format. A local time that a clock change makes
// ambiguous or impossible is refused, since either reading would be a guess.
func parseTime(raw, formatName string, location *time.Location) (time.Time, string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return time.Time{}, "date_required", "Enter the request time."
	}
	format := DateFormats[formatName]
	if formatName == "unix_seconds" {
		seconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || seconds <= 0 || seconds > 1<<40 {
			return time.Time{}, "invalid_date", "Whole seconds since 1970, e.g. " + format.example + "."
		}
		return time.Unix(seconds, 0).UTC(), "", ""
	}
	for _, layout := range format.layouts {
		var parsed time.Time
		var err error
		if format.local {
			parsed, err = time.ParseInLocation(layout, value, location)
		} else {
			parsed, err = time.Parse(layout, value)
		}
		if err != nil {
			continue
		}
		if format.local {
			if code, message := clockChange(parsed, layout, value, location); code != "" {
				return time.Time{}, code, message
			}
		}
		return parsed, "", ""
	}
	return time.Time{}, "invalid_date", fmt.Sprintf("Expected the %s format, e.g. %s.", formatName, format.example)
}

func clockChange(parsed time.Time, layout, value string, location *time.Location) (string, string) {
	wall, _ := time.Parse(layout, value) // The same clock reading, in UTC, to compare against.
	sameWall := func(t time.Time) bool {
		local := t.In(location)
		y, m, d := local.Date()
		wy, wm, wd := wall.Date()
		return y == wy && m == wm && d == wd && local.Hour() == wall.Hour() &&
			local.Minute() == wall.Minute() && local.Second() == wall.Second()
	}
	if !sameWall(parsed) {
		return "nonexistent_time", "This local time is skipped by a clock change, so it can't be read."
	}
	for _, shift := range []time.Duration{-time.Hour, time.Hour} {
		if sameWall(parsed.Add(shift)) {
			return "ambiguous_time", "This local time happens twice when the clocks go back; send it with an offset (rfc3339)."
		}
	}
	return "", ""
}
