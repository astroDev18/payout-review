package backtest

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"time"

	"payoutreview/internal/domain"
)

// Columns is what the mapping step shows: the file's headers with a few sample values, a
// suggested column for each field, and every distinct decision or status word to map. The
// suggestions are only that: nothing is scored until the person sends their mapping.
type Columns struct {
	Kind      string            `json:"kind"`
	Rows      int               `json:"rows"`
	Headers   []Header          `json:"headers"`
	Required  []string          `json:"required"`
	Optional  []string          `json:"optional"`
	Suggested map[string]string `json:"suggested"` // Field -> header.
	Words     []Word            `json:"words"`     // Distinct values of the decision or status column.
	Formats   []DateFormatInfo  `json:"date_formats"`
	Meanings  []string          `json:"meanings"`
}

type Header struct {
	Name    string   `json:"name"`
	Samples []string `json:"samples"`
}

type Word struct {
	Value     string  `json:"value"`
	Count     int     `json:"count"`
	Suggested *string `json:"suggested"`
}

type DateFormatInfo struct {
	Name          string `json:"name"`
	Example       string `json:"example"`
	NeedsTimeZone bool   `json:"needs_time_zone"`
}

// aliases are header names often seen in exports, lowercased with spaces and dashes as "_".
var aliases = map[string][]string{
	"withdrawal_id":    {"withdrawal_id", "withdrawal", "payout_id", "transaction_id", "txn_id", "id", "reference"},
	"customer_id":      {"customer_id", "customer", "player_id", "user_id", "account_id", "member_id"},
	"payout_method_id": {"payout_method_id", "payment_method_id", "method_id", "payout_method", "instrument_id"},
	"amount":           {"amount", "amount_usd", "amount_cents", "payout_amount", "value"},
	"requested_at":     {"requested_at", "request_time", "requested", "created_at", "date", "timestamp"},
	"decision":         {"decision", "outcome", "status", "result", "review_decision"},
	"reviewer":         {"reviewer", "analyst", "reviewed_by", "agent"},
	"note":             {"note", "notes", "comment", "comments"},
	"reference":        {"reference", "merchant_reference", "transaction_id", "deposit_id", "txn_id", "id"},
	"status":           {"status", "state", "resolution"},
	"reason":           {"reason", "decline_reason", "reason_code", "return_reason"},
	"date":             {"date", "decline_date", "created_at", "timestamp"},
}

// wordMeanings suggests what common decision and status words mean, for the person to confirm.
var wordMeanings = map[string]string{
	"approve": "approve", "approved": "approve", "cleared": "approve", "clear": "approve", "paid": "approve",
	"accept": "approve", "accepted": "approve", "released": "approve",
	"hold": "hold", "held": "hold", "pending": "hold", "escalated": "hold", "review": "hold", "on hold": "hold",
	"reject": "reject", "rejected": "reject", "declined": "reject", "denied": "reject", "deny": "reject",
	"cancelled": "reject", "canceled": "reject", "refused": "reject",
}

var statusMeanings = map[string]string{
	"open": "open", "new": "open", "in review": "open", "under review": "open", "disputed - open": "open", "pending": "open", "in progress": "open", "disputed": "open",
	"resolved": "resolved", "closed": "resolved", "won": "resolved", "lost": "resolved",
	"recovered": "resolved", "written off": "resolved", "done": "resolved",
	"closed - won": "resolved", "closed - lost": "resolved", "closed won": "resolved", "closed lost": "resolved",
}

// Inspect reads a file's shape for the mapping step: kind is payouts, declines or tracker.
func Inspect(data []byte, kind string) (Columns, error) {
	t, err := readTable(data)
	if err != nil {
		return Columns{}, err
	}
	c := Columns{Kind: kind, Rows: len(t.records), Suggested: map[string]string{}, Words: []Word{}, Formats: []DateFormatInfo{}}
	var wordField string
	var meanings map[string]string
	switch kind {
	case "payouts":
		c.Required, c.Optional, wordField, meanings = requiredFields, optionalFields, "decision", wordMeanings
		c.Meanings = []string{"approve", "hold", "reject"}
		for _, name := range DateFormatNames() {
			f := DateFormats[name]
			c.Formats = append(c.Formats, DateFormatInfo{name, f.example, f.local})
		}
	case "declines":
		c.Required, c.Optional = declineRequired, declineOptional
	case "tracker":
		c.Required, c.Optional, wordField, meanings = trackerRequired, trackerOptional, "status", statusMeanings
		c.Meanings = []string{"open", "resolved"}
	default:
		return Columns{}, domain.Invalid(domain.Problem{Field: "kind", Code: "invalid_kind", Message: "Use payouts, declines or tracker."})
	}

	for i, name := range t.header {
		h := Header{Name: name, Samples: []string{}}
		for _, record := range t.records {
			if len(h.Samples) == maxSamples {
				break
			}
			if i < len(record) && strings.TrimSpace(record[i]) != "" {
				h.Samples = append(h.Samples, strings.TrimSpace(record[i]))
			}
		}
		c.Headers = append(c.Headers, h)
	}
	used := map[string]bool{}
	for _, field := range append(slices.Clone(c.Required), c.Optional...) {
		for _, alias := range aliases[field] {
			if header, ok := t.findHeader(alias); ok && !used[header] {
				c.Suggested[field], used[header] = header, true
				break
			}
		}
	}
	if header, ok := c.Suggested[wordField]; ok {
		i := slices.Index(t.header, header)
		counts := map[string]int{}
		var order []string
		for _, record := range t.records {
			if i >= len(record) {
				continue
			}
			word := strings.TrimSpace(record[i])
			if counts[normalizeWord(word)] == 0 {
				order = append(order, word)
			}
			counts[normalizeWord(word)]++
		}
		for _, word := range order {
			if len(c.Words) == maxDecisionValues {
				break
			}
			w := Word{Value: word, Count: counts[normalizeWord(word)]}
			if meaning, ok := meanings[normalizeWord(word)]; ok {
				w.Suggested = &meaning
			}
			c.Words = append(c.Words, w)
		}
	}
	return c, nil
}

func (t table) findHeader(alias string) (string, bool) {
	for _, name := range t.header {
		key := strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(name))
		if key == alias {
			return name, true
		}
	}
	return "", false
}

// WriteCSV is the full per-row result, for the Download button.
func WriteCSV(result Result) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"row", "withdrawal_id", "customer_id", "amount", "requested_at", "reviewer_decision",
		"product_recommendation", "comparison", "would_auto_clear", "reasons", "detail"})
	for _, o := range result.Outcomes {
		var codes, messages []string
		for _, r := range o.Reasons {
			codes = append(codes, string(r.Code))
			messages = append(messages, r.Message)
		}
		detail := strings.Join(messages, " ")
		if o.Message != "" {
			detail = o.Message
		}
		_ = w.Write([]string{
			fmt.Sprint(o.Row.Line), safeCell(o.Row.WithdrawalID), safeCell(o.Row.CustomerID), dollars(o.Row.AmountCents),
			o.Row.RequestedAt.UTC().Format(time.RFC3339), string(o.Row.Decision), string(o.Recommendation),
			o.Comparison, fmt.Sprint(o.WouldClear), strings.Join(codes, "; "), safeCell(detail),
		})
	}
	for _, p := range result.Problems {
		_ = w.Write([]string{fmt.Sprint(p.Row), "", "", "", "", "", "", "bad_row", "false", p.Code,
			safeCell(p.Column + ": " + p.Message)})
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// safeCell stops a value from the uploaded file being run as a formula when the download is
// opened in a spreadsheet.
func safeCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}
