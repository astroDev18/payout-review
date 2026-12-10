package backtest

import (
	"fmt"
	"strings"
	"time"

	"payoutreview/internal/domain"
)

// Duplicate is a withdrawal ID that appears on more than one line. The first good line is
// scored; Conflicting says whether the copies disagree on anything.
type Duplicate struct {
	WithdrawalID string `json:"withdrawal_id"`
	Rows         []int  `json:"rows"`
	Conflicting  bool   `json:"conflicting"`
}

// parseRows reads every line, collecting every bad cell rather than stopping at the first, so
// the operator can fix the whole file in one pass. Good lines are returned for scoring.
func parseRows(t table, index map[string]int, o Options, location *time.Location,
	decisions map[string]domain.Recommendation, now time.Time) ([]Row, []RowProblem, []Duplicate) {
	var rows []Row
	var problems []RowProblem
	firstByID := map[string]int{} // Withdrawal ID -> index into rows.
	duplicates := map[string]*Duplicate{}
	var duplicateOrder []string

	for n, record := range t.records {
		line := t.lines[n]
		bad := func(field, code, message string) {
			column := field
			if i, ok := index[field]; ok {
				column = t.header[i]
			}
			problems = append(problems, RowProblem{Row: line, Column: column, Code: code, Message: message})
		}
		if len(record) != len(t.header) {
			bad("", "wrong_column_count", fmt.Sprintf("This line has %d values; the header has %d.", len(record), len(t.header)))
			continue
		}
		cell := func(field string) string {
			if i, ok := index[field]; ok {
				return strings.TrimSpace(record[i])
			}
			return ""
		}
		before := len(problems)
		row := Row{Line: line, Reviewer: cell("reviewer"), Note: cell("note")}
		for _, field := range []string{"withdrawal_id", "customer_id", "payout_method_id"} {
			value := cell(field)
			if value == "" || len(value) > 64 {
				bad(field, "invalid_identifier", "Required, at most 64 characters.")
			}
		}
		row.WithdrawalID, row.CustomerID, row.PayoutMethodID = cell("withdrawal_id"), cell("customer_id"), cell("payout_method_id")

		if cents, code, message := parseAmount(cell("amount"), o.AmountUnit); code != "" {
			bad("amount", code, message)
		} else {
			row.AmountCents = cents
		}
		if at, code, message := parseTime(cell("requested_at"), o.DateFormat, location); code != "" {
			bad("requested_at", code, message)
		} else if at.After(now) {
			bad("requested_at", "future_date", "This request time is in the future.")
		} else {
			row.RequestedAt = at
		}
		row.RawDecision = cell("decision")
		if meaning, ok := decisions[normalizeWord(row.RawDecision)]; ok {
			row.Decision = meaning
		} else if row.RawDecision == "" {
			bad("decision", "decision_required", "Enter the reviewer's decision.")
		} else {
			bad("decision", "unmapped_decision",
				fmt.Sprintf("%q isn't mapped. Map it to approve, hold or reject.", row.RawDecision))
		}
		if len(problems) > before {
			continue
		}

		if first, seen := firstByID[row.WithdrawalID]; seen {
			d := duplicates[row.WithdrawalID]
			if d == nil {
				d = &Duplicate{WithdrawalID: row.WithdrawalID, Rows: []int{rows[first].Line}}
				duplicates[row.WithdrawalID] = d
				duplicateOrder = append(duplicateOrder, row.WithdrawalID)
			}
			d.Rows = append(d.Rows, line)
			if !sameRow(rows[first], row) {
				d.Conflicting = true
			}
			continue
		}
		firstByID[row.WithdrawalID] = len(rows)
		rows = append(rows, row)
	}
	list := make([]Duplicate, 0, len(duplicateOrder))
	for _, id := range duplicateOrder {
		list = append(list, *duplicates[id])
	}
	return rows, problems, list
}

func sameRow(a, b Row) bool {
	return a.CustomerID == b.CustomerID && a.PayoutMethodID == b.PayoutMethodID &&
		a.AmountCents == b.AmountCents && a.RequestedAt.Equal(b.RequestedAt) && a.Decision == b.Decision
}
