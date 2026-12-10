package backtest

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

var (
	declineRequired = []string{"reference", "amount"}
	declineOptional = []string{"customer_id", "reason", "date"}
	trackerRequired = []string{"reference", "status"}
	trackerOptional = []string{"note"}
)

// ReconcileOptions says how to read the processor's decline report and the operator's own
// chargeback tracker, and what each tracker status means.
type ReconcileOptions struct {
	DeclineColumns map[string]string `json:"decline_columns"`
	TrackerColumns map[string]string `json:"tracker_columns"`
	Statuses       map[string]string `json:"statuses"` // Tracker word -> open or resolved.
	AmountUnit     string            `json:"amount_unit"`
	MinutesPerRow  float64           `json:"minutes_per_row"`
}

// FileProblem is a bad cell in one of the two files.
type FileProblem struct {
	File string `json:"file"` // declines or tracker.
	RowProblem
}

type Unmatched struct {
	Row         int    `json:"row"`
	Reference   string `json:"reference"`
	AmountCents int64  `json:"amount_cents"`
	Code        string `json:"code"` // no_deposit, amount_differs, customer_differs.
	Message     string `json:"message"`
}

type TrackerOnly struct {
	Row       int    `json:"row"`
	Reference string `json:"reference"`
	Status    string `json:"status"`
}

// ReconcileReport counts each decline-report row once, in exactly one bucket: already resolved
// in the tracker, matched to a deposit on file, or unmatched. Tracker rows with no decline are
// counted apart.
type ReconcileReport struct {
	DeclineRows      int           `json:"decline_rows"`
	TrackerRows      int           `json:"tracker_rows"`
	Matched          int           `json:"matched"`
	Unmatched        int           `json:"unmatched"`
	AlreadyResolved  int           `json:"already_resolved"`
	TrackerOnly      int           `json:"tracker_only"`
	UnmatchedRows    []Unmatched   `json:"unmatched_rows"`
	TrackerOnlyRows  []TrackerOnly `json:"tracker_only_rows"`
	RowProblems      []FileProblem `json:"row_problems"`
	BadRowCount      int           `json:"bad_row_count"`
	DuplicateDecline []Duplicate   `json:"duplicate_declines"`
	DuplicateTracker []Duplicate   `json:"duplicate_tracker_rows"`
	MinutesPerRow    float64       `json:"minutes_per_row"`
	HoursSaved       string        `json:"hours_saved"`
	Formula          string        `json:"formula"`
	Truncated        bool          `json:"truncated"`
}

type declineRow struct {
	line        int
	reference   string
	amountCents int64
	customerID  string
}

type trackerRow struct {
	line      int
	reference string
	status    string // open or resolved.
	word      string
}

// Reconcile matches a decline report against the deposits on file and the tracker. Call it in
// a read-only transaction.
func Reconcile(ctx context.Context, q *db.Queries, declines, tracker []byte, o ReconcileOptions) (ReconcileReport, error) {
	var problems []domain.Problem
	declineTable, err := readTable(declines)
	if err != nil {
		return ReconcileReport{}, renamed(err, "declines")
	}
	trackerTable, err := readTable(tracker)
	if err != nil {
		return ReconcileReport{}, renamed(err, "tracker")
	}
	if o.AmountUnit != "dollars" && o.AmountUnit != "cents" {
		problems = append(problems, domain.Problem{Field: "options.amount_unit", Code: "invalid_amount_unit",
			Message: `Say whether amounts are in "dollars" or "cents".`})
	}
	if !(o.MinutesPerRow > 0 && o.MinutesPerRow <= 480) {
		problems = append(problems, domain.Problem{Field: "options.minutes_per_row", Code: "minutes_required",
			Message: "Enter the minutes a person spends matching one row: more than 0, at most 480."})
	}
	statuses := map[string]string{}
	if len(o.Statuses) == 0 {
		problems = append(problems, domain.Problem{Field: "options.statuses", Code: "statuses_required",
			Message: "Map each tracker status to open or resolved."})
	}
	for word, meaning := range o.Statuses {
		if meaning != "open" && meaning != "resolved" {
			problems = append(problems, domain.Problem{Field: "options.statuses." + word, Code: "invalid_status",
				Message: "Map it to open or resolved."})
			continue
		}
		statuses[normalizeWord(word)] = meaning
	}
	declineIndex, p1 := declineTable.columnIndex(o.DeclineColumns, declineRequired, declineOptional)
	trackerIndex, p2 := trackerTable.columnIndex(o.TrackerColumns, trackerRequired, trackerOptional)
	for _, p := range p1 {
		p.Field = strings.Replace(p.Field, "options.columns", "options.decline_columns", 1)
		problems = append(problems, p)
	}
	for _, p := range p2 {
		p.Field = strings.Replace(p.Field, "options.columns", "options.tracker_columns", 1)
		problems = append(problems, p)
	}
	if len(problems) > 0 {
		return ReconcileReport{}, domain.Invalid(problems...)
	}

	report := ReconcileReport{
		DeclineRows: len(declineTable.records), TrackerRows: len(trackerTable.records),
		UnmatchedRows: []Unmatched{}, TrackerOnlyRows: []TrackerOnly{}, RowProblems: []FileProblem{},
		MinutesPerRow: o.MinutesPerRow,
	}
	declineRows, declineDuplicates := readDeclines(declineTable, declineIndex, o.AmountUnit, &report)
	if unmapped := unmappedStatuses(trackerTable, trackerIndex, statuses); len(unmapped) > 0 {
		// A tracker row decides whether its decline counts as new work, so a status nobody mapped
		// would change the counts by a guess. The whole run waits for the mapping instead.
		return ReconcileReport{}, domain.Invalid(domain.Problem{
			Field: "options.statuses", Code: "unmapped_status",
			Message: "Map every tracker status to open or resolved. Not mapped: " + strings.Join(unmapped, ", ") + ".",
		})
	}
	trackerRows, trackerDuplicates := readTracker(trackerTable, trackerIndex, statuses, &report)
	report.DuplicateDecline, report.DuplicateTracker = declineDuplicates, trackerDuplicates

	references := make([]string, 0, len(declineRows))
	for _, r := range declineRows {
		references = append(references, r.reference)
	}
	deposits := map[string]db.Deposit{}
	for start := 0; start < len(references); start += batchSize {
		found, err := q.DepositsByID(ctx, references[start:min(start+batchSize, len(references))])
		if err != nil {
			return ReconcileReport{}, fmt.Errorf("load deposits: %w", err)
		}
		for _, d := range found {
			deposits[d.ID] = d
		}
	}

	byReference := map[string]trackerRow{}
	for _, t := range trackerRows {
		byReference[t.reference] = t
	}
	declined := map[string]bool{}
	for _, r := range declineRows {
		declined[r.reference] = true
		if t, ok := byReference[r.reference]; ok && t.status == "resolved" {
			report.AlreadyResolved++
			continue
		}
		deposit, found := deposits[r.reference]
		code, message := "", ""
		switch {
		case !found:
			code, message = "no_deposit", "No deposit with this reference is on file."
		case deposit.AmountCents != r.amountCents:
			code, message = "amount_differs", fmt.Sprintf("The deposit on file is for %s.", dollars(deposit.AmountCents))
		case r.customerID != "" && deposit.CustomerID != r.customerID:
			code, message = "customer_differs", "The deposit on file belongs to a different customer."
		}
		if code == "" {
			report.Matched++
			continue
		}
		report.Unmatched++
		if len(report.UnmatchedRows) < ListLimit {
			report.UnmatchedRows = append(report.UnmatchedRows, Unmatched{
				Row: r.line, Reference: r.reference, AmountCents: r.amountCents, Code: code, Message: message,
			})
		} else {
			report.Truncated = true
		}
	}
	for _, t := range trackerRows {
		if declined[t.reference] {
			continue
		}
		report.TrackerOnly++
		if len(report.TrackerOnlyRows) < ListLimit {
			report.TrackerOnlyRows = append(report.TrackerOnlyRows, TrackerOnly{Row: t.line, Reference: t.reference, Status: t.word})
		} else {
			report.Truncated = true
		}
	}
	tenths := int64(float64(report.Matched)*o.MinutesPerRow/6 + 0.5)
	report.HoursSaved = fmt.Sprintf("%d.%d", tenths/10, tenths%10)
	report.Formula = fmt.Sprintf("%d matched rows × %s minutes per row ÷ 60 = %s hours",
		report.Matched, trimFloat(o.MinutesPerRow), report.HoursSaved)
	if len(report.RowProblems) > ListLimit {
		report.RowProblems, report.Truncated = report.RowProblems[:ListLimit], true
	}
	return report, nil
}

func renamed(err error, file string) error {
	var e *domain.Error
	if errors.As(err, &e) {
		for i := range e.Problems {
			e.Problems[i].Field = file
		}
	}
	return err
}

func readDeclines(t table, index map[string]int, unit string, report *ReconcileReport) ([]declineRow, []Duplicate) {
	var rows []declineRow
	first := map[string]int{}
	duplicates := map[string]*Duplicate{}
	var order []string
	for n, record := range t.records {
		line := t.lines[n]
		bad := func(field, code, message string) {
			report.BadRowCount++
			report.RowProblems = append(report.RowProblems, FileProblem{"declines", RowProblem{
				Row: line, Column: columnName(t, index, field), Code: code, Message: message}})
		}
		if len(record) != len(t.header) {
			bad("", "wrong_column_count", fmt.Sprintf("This line has %d values; the header has %d.", len(record), len(t.header)))
			continue
		}
		reference := strings.TrimSpace(record[index["reference"]])
		if reference == "" || len(reference) > 64 {
			bad("reference", "invalid_identifier", "Required, at most 64 characters.")
			continue
		}
		cents, code, message := parseAmount(record[index["amount"]], unit)
		if code != "" {
			bad("amount", code, message)
			continue
		}
		row := declineRow{line: line, reference: reference, amountCents: cents}
		if i, ok := index["customer_id"]; ok {
			row.customerID = strings.TrimSpace(record[i])
		}
		if at, seen := first[reference]; seen {
			d := duplicates[reference]
			if d == nil {
				d = &Duplicate{WithdrawalID: reference, Rows: []int{rows[at].line}}
				duplicates[reference] = d
				order = append(order, reference)
			}
			d.Rows = append(d.Rows, line)
			d.Conflicting = d.Conflicting || rows[at].amountCents != cents || rows[at].customerID != row.customerID
			continue
		}
		first[reference] = len(rows)
		rows = append(rows, row)
	}
	return rows, collect(duplicates, order)
}

func readTracker(t table, index map[string]int, statuses map[string]string, report *ReconcileReport) ([]trackerRow, []Duplicate) {
	var rows []trackerRow
	first := map[string]int{}
	duplicates := map[string]*Duplicate{}
	var order []string
	for n, record := range t.records {
		line := t.lines[n]
		bad := func(field, code, message string) {
			report.BadRowCount++
			report.RowProblems = append(report.RowProblems, FileProblem{"tracker", RowProblem{
				Row: line, Column: columnName(t, index, field), Code: code, Message: message}})
		}
		if len(record) != len(t.header) {
			bad("", "wrong_column_count", fmt.Sprintf("This line has %d values; the header has %d.", len(record), len(t.header)))
			continue
		}
		reference := strings.TrimSpace(record[index["reference"]])
		if reference == "" || len(reference) > 64 {
			bad("reference", "invalid_identifier", "Required, at most 64 characters.")
			continue
		}
		word := strings.TrimSpace(record[index["status"]])
		status, ok := statuses[normalizeWord(word)]
		if !ok {
			bad("status", "unmapped_status", fmt.Sprintf("%q isn't mapped. Map it to open or resolved.", word))
			continue
		}
		if at, seen := first[reference]; seen {
			d := duplicates[reference]
			if d == nil {
				d = &Duplicate{WithdrawalID: reference, Rows: []int{rows[at].line}}
				duplicates[reference] = d
				order = append(order, reference)
			}
			d.Rows = append(d.Rows, line)
			d.Conflicting = d.Conflicting || rows[at].status != status
			continue
		}
		first[reference] = len(rows)
		rows = append(rows, trackerRow{line: line, reference: reference, status: status, word: word})
	}
	return rows, collect(duplicates, order)
}

func unmappedStatuses(t table, index map[string]int, statuses map[string]string) []string {
	var unmapped []string
	seen := map[string]bool{}
	for _, record := range t.records {
		if index["status"] >= len(record) {
			continue
		}
		word := strings.TrimSpace(record[index["status"]])
		if _, ok := statuses[normalizeWord(word)]; !ok && !seen[normalizeWord(word)] {
			seen[normalizeWord(word)] = true
			unmapped = append(unmapped, fmt.Sprintf("%q", word))
		}
	}
	return unmapped
}

func columnName(t table, index map[string]int, field string) string {
	if i, ok := index[field]; ok {
		return t.header[i]
	}
	return field
}

func collect(duplicates map[string]*Duplicate, order []string) []Duplicate {
	list := make([]Duplicate, 0, len(order))
	for _, id := range order {
		list = append(list, *duplicates[id])
	}
	return list
}

func dollars(cents int64) string {
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}
