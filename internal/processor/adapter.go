// Package processor takes in what payment processors report: payout callbacks, and declined or
// charged-back deposits, by webhook or by report. Each processor plugs in through an Adapter that
// knows its signature scheme, its status words and its report format. Everything a processor says
// is kept as an append-only fact; a fact becomes a case matched to the customer, deposit and
// withdrawal, or an "unmatched" case for a person. Nothing is dropped and no word is guessed.
package processor

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"payoutreview/internal/domain"
)

// Kind is what a reported item is about: money coming in, or a payout going out.
type Kind string

const (
	KindDeposit Kind = "deposit"
	KindPayout  Kind = "payout"
)

// Item is one thing a processor reported, in its own words: Status is exactly as sent.
type Item struct {
	EventID         string     `json:"event_id,omitempty"` // The processor's webhook event ID.
	Kind            Kind       `json:"kind"`
	ItemRef         string     `json:"item_ref"`                 // The processor's ID for this dispute, return or payment.
	TransactionID   string     `json:"transaction_id,omitempty"` // The processor's ID for the payment.
	Reference       string     `json:"reference,omitempty"`      // Our ID as we gave it: a deposit or withdrawal ID.
	Status          string     `json:"status"`
	AmountCents     int64      `json:"amount_cents,omitempty"` // 0 when the processor didn't say.
	ReasonCode      string     `json:"reason_code,omitempty"`
	OccurredAt      time.Time  `json:"occurred_at"`
	TransactionDate *time.Time `json:"transaction_date,omitempty"` // When the payment itself was made.
	Row             int        `json:"row,omitempty"`              // The report row, for a report.
}

// factKey is what makes two sightings the same fact: this status, for this dispute or payment.
// A webhook and the daily report describe the same chargeback with the same key.
func (i Item) factKey() string {
	return strings.ToLower(string(i.Kind) + "|" + i.ItemRef + "|" + normalizeWord(i.Status))
}

// hash identifies the item's content, so a retried webhook can be told from a changed one.
func (i Item) hash() string {
	copied := i
	copied.EventID, copied.Row = "", 0
	encoded, _ := json.Marshal(copied)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func (i Item) problems() []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if i.Kind != KindDeposit && i.Kind != KindPayout {
		add("kind", "invalid_kind", "deposit or payout.")
	}
	for _, f := range []struct{ field, value string }{{"item_ref", i.ItemRef}, {"status", i.Status}} {
		if strings.TrimSpace(f.value) == "" || len(f.value) > 128 {
			add(f.field, "invalid_field", "Required, at most 128 characters.")
		}
	}
	if i.Reference == "" && i.TransactionID == "" {
		add("reference", "no_identifier", "A reference or a transaction ID is needed to match it.")
	}
	if len(i.Reference) > 128 || len(i.TransactionID) > 128 || len(i.ReasonCode) > 64 {
		add("reference", "invalid_field", "Identifiers at most 128 characters, reason codes 64.")
	}
	if i.AmountCents < 0 {
		add("amount", "invalid_amount", "Not negative.")
	}
	if i.OccurredAt.IsZero() {
		add("occurred_at", "invalid_timestamp", "Required.")
	}
	return problems
}

func normalizeWord(word string) string { return strings.ToLower(strings.TrimSpace(word)) }

// Info describes an adapter for people: what it is, and what it's built from.
type Info struct {
	Name            string   `json:"name"`
	Label           string   `json:"label"`
	Example         bool     `json:"example"` // Built from public documentation, not a partnership.
	Basis           string   `json:"basis"`   // What the format is based on, and what is assumed.
	Sources         []string `json:"sources"`
	Signature       string   `json:"signature"`
	SignatureHeader string   `json:"signature_header,omitempty"`
	WebhookEncoding string   `json:"webhook_encoding"`
	ReportColumns   []string `json:"report_columns"`
	ReportDates     string   `json:"report_dates"`
	ReportAmounts   string   `json:"report_amounts"`
}

// Adapter is everything that differs between processors.
type Adapter interface {
	Info() Info
	// Verify checks a webhook's signature against any of the adapter's keys (several during a
	// key rotation), and its timestamp where the scheme has one.
	Verify(header http.Header, body []byte, keys [][]byte, now time.Time) error
	ParseWebhook(header http.Header, body []byte) ([]Item, error)
	ParseReport(data []byte) ([]Item, []RowProblem, error)
	// Build writes a signed webhook for an item as the processor would send it: the simulator,
	// the demo and the tests use it, so they exercise the same parser and verifier.
	Build(item Item, key []byte, now time.Time) ([]byte, http.Header, error)
	BuiltIn() StatusMap
}

// RowProblem is one cell of a report that couldn't be read.
type RowProblem struct {
	Row     int    `json:"row"`
	Column  string `json:"column"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrSignature is any signature failure; its message says which.
var ErrSignature = errors.New("invalid signature")

type signatureError struct{ reason string }

func (e signatureError) Error() string { return e.reason }
func (e signatureError) Is(target error) bool {
	return target == ErrSignature
}

// --- The data-driven engine: an adapter is a spec, not code. ---

// field is where one Item field sits in a webhook (a dot path in JSON, a name in a form) or a
// report (a column header).
type fields struct {
	EventID, Kind, ItemRef, TransactionID, Reference, Status, Amount, ReasonCode, OccurredAt, TransactionDate string
}

type spec struct {
	info    Info
	scheme  scheme
	webhook fields
	report  fields
	kinds   map[string]Kind // The processor's word for deposit or payout.
	amounts string          // "cents" or "dollars" in the webhook.
	times   string          // A Go time layout, or "unix", in the webhook.
	// The report's, when they differ from the webhook's.
	reportAmounts, reportTimes string
	statuses                   StatusMap
	// ItemRef falls back to the transaction ID when the processor has no separate ID for the
	// event, which is common in pay-by-bank: the payment ID is the return's ID.
	itemRefIsTransaction bool
}

func (s spec) Info() Info         { return s.info }
func (s spec) BuiltIn() StatusMap { return s.statuses.clone() }

func (s spec) Verify(header http.Header, body []byte, keys [][]byte, now time.Time) error {
	if len(keys) == 0 {
		return signatureError{"No key is configured for this processor."}
	}
	return s.scheme.verify(header, body, keys, now)
}

func (s spec) ParseWebhook(_ http.Header, body []byte) ([]Item, error) {
	values, err := s.decode(body)
	if err != nil {
		return nil, err
	}
	item, problems := s.item(values, s.webhook, s.amounts, s.times)
	if len(problems) > 0 {
		return nil, domain.Invalid(problems...)
	}
	return []Item{item}, nil
}

// decode reads a webhook body into a lookup by field path.
func (s spec) decode(body []byte) (func(string) string, error) {
	if s.info.WebhookEncoding == "form" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, domain.Invalid(domain.Problem{Field: "body", Code: "invalid_body", Message: "Not a form-encoded body."})
		}
		return form.Get, nil
	}
	var document map[string]any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil, domain.Invalid(domain.Problem{Field: "body", Code: "invalid_body", Message: "Not a JSON object."})
	}
	return func(path string) string { return lookup(document, path) }, nil
}

func lookup(document map[string]any, path string) string {
	if path == "" {
		return ""
	}
	var current any = document
	for _, part := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[part]
	}
	switch v := current.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// item reads one Item through the spec's field names, collecting every problem.
func (s spec) item(get func(string) string, f fields, amountUnit, layout string) (Item, []domain.Problem) {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	item := Item{
		EventID: get(f.EventID), ItemRef: get(f.ItemRef), TransactionID: get(f.TransactionID),
		Reference: get(f.Reference), Status: get(f.Status), ReasonCode: get(f.ReasonCode),
	}
	if kind, ok := s.kinds[normalizeWord(get(f.Kind))]; ok {
		item.Kind = kind
	} else {
		add(f.Kind, "unknown_kind", fmt.Sprintf("%q is not a kind this processor sends.", get(f.Kind)))
	}
	if s.itemRefIsTransaction && item.ItemRef == "" {
		item.ItemRef = item.TransactionID
	}
	if raw := get(f.Amount); raw != "" {
		cents, problem := parseAmount(raw, amountUnit)
		if problem != "" {
			add(f.Amount, "invalid_amount", problem)
		}
		item.AmountCents = cents
	}
	occurred, problem := parseTime(get(f.OccurredAt), layout)
	if problem != "" {
		add(f.OccurredAt, "invalid_timestamp", problem)
	}
	item.OccurredAt = occurred
	if raw := get(f.TransactionDate); raw != "" {
		at, problem := parseTime(raw, layout)
		if problem != "" {
			add(f.TransactionDate, "invalid_timestamp", problem)
		} else {
			item.TransactionDate = &at
		}
	}
	if len(problems) == 0 {
		for _, p := range item.problems() {
			add(p.Field, p.Code, p.Message)
		}
	}
	return item, problems
}

// parseTime reads a time in the layout; on failure it returns a message for the person sending.
func parseTime(raw, layout string) (time.Time, string) {
	if raw == "" {
		return time.Time{}, "Required."
	}
	if layout == "unix" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, "Unix seconds."
		}
		return time.Unix(seconds, 0).UTC(), ""
	}
	at, err := time.Parse(layout, raw)
	if err != nil {
		return time.Time{}, fmt.Sprintf("Expected a time like %s.", layout)
	}
	return at.UTC(), ""
}

// parseAmount reads cents exactly: whole cents, or dollars with at most two decimals. Nothing is
// rounded; anything else is refused, with a message for the person sending.
func parseAmount(raw, unit string) (int64, string) {
	const dollarsOnly = "Dollars with at most two decimals, e.g. 25.00."
	raw = strings.TrimSpace(raw)
	if unit == "cents" {
		cents, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || cents < 0 {
			return 0, "Whole cents."
		}
		return cents, ""
	}
	whole, fraction, hasFraction := strings.Cut(strings.TrimPrefix(raw, "$"), ".")
	if whole == "" || len(fraction) > 2 || (hasFraction && fraction == "") {
		return 0, dollarsOnly
	}
	dollars, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || dollars < 0 || dollars > 1_000_000_000 {
		return 0, dollarsOnly
	}
	cents := int64(0)
	if fraction != "" {
		for len(fraction) < 2 {
			fraction += "0"
		}
		if cents, err = strconv.ParseInt(fraction, 10, 64); err != nil {
			return 0, dollarsOnly
		}
	}
	return dollars*100 + cents, ""
}

func formatAmount(cents int64, unit string) string {
	if unit == "cents" {
		return strconv.FormatInt(cents, 10)
	}
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

func (s spec) formatTime(at time.Time) string {
	if s.times == "unix" {
		return strconv.FormatInt(at.Unix(), 10)
	}
	return at.UTC().Format(s.times)
}

// MaxReportBytes and MaxReportRows bound one report upload.
const (
	MaxReportBytes = 10 << 20
	MaxReportRows  = 20_000
)

// ParseReport reads a CSV by the spec's column names. Every bad cell is reported by row and
// column; good rows are still returned.
func (s spec) ParseReport(data []byte) ([]Item, []RowProblem, error) {
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, nil, domain.Invalid(domain.Problem{Field: "file", Code: "empty_file", Message: "The report is empty."})
	}
	if err != nil {
		return nil, nil, domain.Invalid(domain.Problem{Field: "file", Code: "not_csv", Message: "The report isn't a readable CSV."})
	}
	index := map[string]int{}
	for i, name := range header {
		index[strings.TrimSpace(name)] = i
	}
	var missing []string
	for _, column := range s.info.ReportColumns {
		if _, ok := index[column]; !ok {
			missing = append(missing, column)
		}
	}
	if len(missing) > 0 {
		return nil, nil, domain.Invalid(domain.Problem{
			Field: "file", Code: "missing_columns",
			Message: fmt.Sprintf("This %s report needs the columns %s.", s.info.Label, strings.Join(missing, ", ")),
		})
	}
	var items []Item
	var problems []RowProblem
	row := 1
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		row++
		if row-1 > MaxReportRows {
			return nil, nil, domain.Invalid(domain.Problem{
				Field: "file", Code: "too_many_rows", Message: fmt.Sprintf("At most %d rows per report.", MaxReportRows),
			})
		}
		if err != nil || len(record) != len(header) {
			problems = append(problems, RowProblem{Row: row, Code: "wrong_column_count",
				Message: fmt.Sprintf("Expected %d cells, as in the header.", len(header))})
			continue
		}
		get := func(column string) string {
			if i, ok := index[column]; ok && column != "" {
				return strings.TrimSpace(record[i])
			}
			return ""
		}
		item, itemProblems := s.item(get, s.report, cmp.Or(s.reportAmounts, s.amounts), cmp.Or(s.reportTimes, s.times))
		for _, p := range itemProblems {
			problems = append(problems, RowProblem{Row: row, Column: p.Field, Code: p.Code, Message: p.Message})
		}
		if len(itemProblems) == 0 {
			item.Row = row
			items = append(items, item)
		}
	}
	if row == 1 {
		return nil, nil, domain.Invalid(domain.Problem{Field: "file", Code: "no_rows", Message: "The report has a header but no rows."})
	}
	return items, problems, nil
}

// Build writes the item as this processor's webhook, signed with key.
func (s spec) Build(item Item, key []byte, now time.Time) ([]byte, http.Header, error) {
	values := map[string]string{}
	set := func(path, value string) {
		if path != "" && value != "" {
			values[path] = value
		}
	}
	f := s.webhook
	set(f.EventID, item.EventID)
	for word, kind := range s.kinds {
		if kind == item.Kind && values[f.Kind] == "" {
			set(f.Kind, word)
		}
	}
	if !s.itemRefIsTransaction || item.ItemRef != item.TransactionID {
		set(f.ItemRef, item.ItemRef)
	}
	set(f.TransactionID, item.TransactionID)
	set(f.Reference, item.Reference)
	set(f.Status, item.Status)
	if item.AmountCents > 0 {
		set(f.Amount, formatAmount(item.AmountCents, s.amounts))
	}
	set(f.ReasonCode, item.ReasonCode)
	set(f.OccurredAt, s.formatTime(item.OccurredAt))
	if item.TransactionDate != nil {
		set(f.TransactionDate, s.formatTime(*item.TransactionDate))
	}
	var body []byte
	if s.info.WebhookEncoding == "form" {
		form := url.Values{}
		for k, v := range values {
			form.Set(k, v)
		}
		body = []byte(form.Encode())
	} else {
		document := map[string]any{}
		for path, value := range values {
			place(document, path, value)
		}
		var err error
		if body, err = json.Marshal(document); err != nil {
			return nil, nil, err
		}
	}
	return s.scheme.sign(body, key, now)
}

func place(document map[string]any, path, value string) {
	parts := strings.Split(path, ".")
	current := document
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			current[part] = next
		}
		current = next
	}
	current[parts[len(parts)-1]] = value
}
