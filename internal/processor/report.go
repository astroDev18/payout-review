package processor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// ReportSummary is what one report did. Every row is accounted for: applied, already on file,
// not understood, matched to nothing, refused as out of order, or unreadable (each a case).
type ReportSummary struct {
	ReportID    int64          `json:"report_id"`
	Adapter     string         `json:"adapter"`
	Duplicate   bool           `json:"duplicate"` // The same file was sent before: nothing applied again.
	Rows        int            `json:"rows"`
	Outcomes    map[string]int `json:"outcomes"`
	AlreadySeen int            `json:"already_on_file"`
	RowProblems []RowProblem   `json:"row_problems"`
	Results     []Ack          `json:"results"`
	Discrepancy *Discrepancy   `json:"discrepancy"`
	TrackerOnly []string       `json:"tracker_only"`
	CasesOpened []CaseRef      `json:"cases"`
	ReceivedAt  time.Time      `json:"received_at"`
	Rechecked   int            `json:"withdrawals_rechecked"`
}

// Discrepancy is a report that disagrees with the webhooks received for the same span.
type Discrepancy struct {
	CaseID      string   `json:"case_id"`
	ReportOnly  []string `json:"report_only"`  // In the report, never sent by webhook.
	WebhookOnly []string `json:"webhook_only"` // Sent by webhook, missing from the report.
}

// Report takes one processor report, and optionally the operator's tracker. The same bytes sent
// again return the first report's summary and apply nothing.
func (e Env) Report(ctx context.Context, adapter Adapter, filename string, data, tracker []byte) (ReportSummary, error) {
	name := adapter.Info().Name
	if len(data) > MaxReportBytes {
		return ReportSummary{}, domain.Invalid(domain.Problem{Field: "file", Code: "file_too_large",
			Message: fmt.Sprintf("At most %d MB per report.", MaxReportBytes>>20)})
	}
	digest := sha256.Sum256(append(append([]byte{}, data...), tracker...))
	hash := hex.EncodeToString(digest[:])
	if err := e.Q.LockKey(ctx, "report|"+name+"|"+hash); err != nil {
		return ReportSummary{}, err
	}
	if earlier, err := store.Optional(e.Q.GetProcessorReportByHash(ctx, db.GetProcessorReportByHashParams{
		Adapter: name, BodyHash: hash,
	})); err != nil {
		return ReportSummary{}, err
	} else if earlier != nil {
		var summary ReportSummary
		if err := json.Unmarshal(earlier.Summary, &summary); err != nil {
			return ReportSummary{}, err
		}
		summary.Duplicate = true
		return summary, nil
	}
	items, problems, err := adapter.ParseReport(data)
	if err != nil {
		return ReportSummary{}, err
	}
	var trackerRows []trackerRow
	if len(tracker) > 0 {
		if trackerRows, err = readTracker(tracker); err != nil {
			return ReportSummary{}, err
		}
	}
	if err := e.heardFrom(ctx, name); err != nil {
		return ReportSummary{}, err
	}

	// The report's ID is reserved first so each sighting can name it; the report row itself, with
	// the summary a resend gets back, is written last in the same transaction.
	reportID, err := e.Q.NextProcessorReportID(ctx)
	if err != nil {
		return ReportSummary{}, err
	}
	summary := ReportSummary{ReportID: reportID, Adapter: name, Rows: len(items) + countRows(problems),
		Outcomes: map[string]int{}, RowProblems: problems, ReceivedAt: e.Now, TrackerOnly: []string{},
		CasesOpened: []CaseRef{}, Results: []Ack{}}
	report := db.ProcessorReport{ID: reportID}
	var factIDs []int64
	var from, to time.Time
	for _, item := range items {
		ack, err := e.Receive(ctx, adapter, item, Sighting{Source: "report", ReportID: &report.ID, Row: item.Row})
		if err != nil {
			var invalid *domain.Error
			if errors.As(err, &invalid) && invalid.Kind == domain.KindInvalid {
				for _, p := range invalid.Problems {
					summary.RowProblems = append(summary.RowProblems, RowProblem{Row: item.Row, Column: p.Field, Code: p.Code, Message: p.Message})
				}
				continue
			}
			return ReportSummary{}, err
		}
		summary.Results = append(summary.Results, ack)
		if ack.Duplicate {
			summary.AlreadySeen++
		} else {
			summary.Outcomes[ack.Outcome]++
		}
		summary.Rechecked += ack.Rerun
		for _, c := range ack.Cases {
			if !slices.Contains(summary.CasesOpened, c) {
				summary.CasesOpened = append(summary.CasesOpened, c)
			}
		}
		if item.Kind == KindDeposit && ack.FactID != nil {
			factIDs = append(factIDs, *ack.FactID)
			if from.IsZero() || item.OccurredAt.Before(from) {
				from = item.OccurredAt
			}
			if item.OccurredAt.After(to) {
				to = item.OccurredAt
			}
		}
	}
	// An unreadable row is a case for a person, never a silent skip.
	for _, row := range rowsWithProblems(summary.RowProblems) {
		c, _, err := e.openCase(ctx, newCase{
			adapter: name, kind: "unreadable_row", itemRef: fmt.Sprintf("report:%d:row:%d", report.ID, row.row),
			details: map[string]any{"report_id": report.ID, "filename": filename, "row": row.row, "problems": row.problems},
		})
		if err != nil {
			return ReportSummary{}, err
		}
		summary.CasesOpened = append(summary.CasesOpened, CaseRef{ID: c.ID, Kind: c.Kind})
	}
	if summary.Discrepancy, err = e.discrepancy(ctx, name, report.ID, factIDs, from, to); err != nil {
		return ReportSummary{}, err
	}
	if summary.Discrepancy != nil {
		summary.CasesOpened = append(summary.CasesOpened, CaseRef{ID: uuid.MustParse(summary.Discrepancy.CaseID), Kind: "discrepancy"})
	}
	if summary.TrackerOnly, err = e.trackerOnly(ctx, name, report.ID, items, trackerRows, &summary); err != nil {
		return ReportSummary{}, err
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		return ReportSummary{}, err
	}
	if _, err := e.Q.InsertProcessorReport(ctx, db.InsertProcessorReportParams{
		ID: reportID, Adapter: name, BodyHash: hash, Filename: truncate(filename, 255), Rows: int32(summary.Rows),
		Summary: encoded, ReceivedBy: e.Actor.ID, ReceivedAt: e.Now,
	}); err != nil {
		return ReportSummary{}, err
	}
	return summary, nil
}

// discrepancy compares the report with the webhooks received for the span it covers. It only
// applies to a processor that sends webhooks at all; a report-only processor has nothing to
// disagree with.
func (e Env) discrepancy(ctx context.Context, adapter string, reportID int64, factIDs []int64, from, to time.Time) (*Discrepancy, error) {
	if len(factIDs) == 0 {
		return nil, nil
	}
	webhook, err := e.Q.WebhookFactsBetween(ctx, db.WebhookFactsBetweenParams{Adapter: adapter, FromAt: from, ToAt: to})
	if err != nil {
		return nil, err
	}
	sends, err := e.Q.AdapterSendsWebhooks(ctx, adapter)
	if err != nil || !sends {
		return nil, err
	}
	inReport := map[int64]bool{}
	d := Discrepancy{ReportOnly: []string{}, WebhookOnly: []string{}}
	for _, id := range factIDs {
		inReport[id] = true
		sent, err := e.Q.HasWebhookSighting(ctx, id)
		if err != nil {
			return nil, err
		}
		if !sent {
			fact, err := e.Q.GetProcessorEvent(ctx, id)
			if err != nil {
				return nil, err
			}
			d.ReportOnly = append(d.ReportOnly, fact.ItemRef+" "+fact.RawStatus)
		}
	}
	for _, fact := range webhook {
		if !inReport[fact.ID] {
			d.WebhookOnly = append(d.WebhookOnly, fact.ItemRef+" "+fact.RawStatus)
		}
	}
	if len(d.ReportOnly) == 0 && len(d.WebhookOnly) == 0 {
		return nil, nil
	}
	c, _, err := e.openCase(ctx, newCase{
		adapter: adapter, kind: "discrepancy", itemRef: fmt.Sprintf("report:%d", reportID),
		details: map[string]any{
			"report_id": reportID, "report_rows": len(factIDs), "webhook_events": len(webhook),
			"report_only": d.ReportOnly, "webhook_only": d.WebhookOnly, "from": from, "to": to,
		},
	})
	if err != nil {
		return nil, err
	}
	d.CaseID = c.ID.String()
	return &d, nil
}

type trackerRow struct {
	row       int
	reference string
	status    string
}

// readTracker reads the operator's chargeback tracker: a reference column, and optionally status.
func readTracker(data []byte) ([]trackerRow, error) {
	reader := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})))
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, domain.Invalid(domain.Problem{Field: "tracker", Code: "not_csv", Message: "The tracker isn't a readable CSV."})
	}
	reference, status := -1, -1
	for i, name := range header {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "reference":
			reference = i
		case "status":
			status = i
		}
	}
	if reference < 0 {
		return nil, domain.Invalid(domain.Problem{Field: "tracker", Code: "missing_columns",
			Message: "The tracker needs a reference column (the processor's dispute or payment ID)."})
	}
	var rows []trackerRow
	for row := 2; ; row++ {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || reference >= len(record) || strings.TrimSpace(record[reference]) == "" {
			continue
		}
		t := trackerRow{row: row, reference: strings.TrimSpace(record[reference])}
		if status >= 0 && status < len(record) {
			t.status = strings.TrimSpace(record[status])
		}
		rows = append(rows, t)
	}
	return rows, nil
}

// trackerOnly opens a case for each tracker row the report doesn't have and no case already
// covers: work the operator is tracking that the processor isn't reporting.
func (e Env) trackerOnly(ctx context.Context, adapter string, reportID int64, items []Item, rows []trackerRow, summary *ReportSummary) ([]string, error) {
	known := map[string]bool{}
	for _, item := range items {
		for _, id := range []string{item.ItemRef, item.TransactionID, item.Reference} {
			if id != "" {
				known[strings.ToLower(id)] = true
			}
		}
	}
	only := []string{}
	for _, row := range rows {
		if known[strings.ToLower(row.reference)] {
			continue
		}
		covered := false
		for _, kind := range []string{"chargeback", "decline", "unmatched"} {
			existing, err := store.Optional(e.Q.FindProcessorCase(ctx, db.FindProcessorCaseParams{Adapter: adapter, Kind: kind, ItemRef: row.reference}))
			if err != nil {
				return nil, err
			}
			covered = covered || existing != nil
		}
		if covered {
			continue
		}
		c, _, err := e.openCase(ctx, newCase{
			adapter: adapter, kind: "tracker_only", itemRef: row.reference,
			details: map[string]any{"report_id": reportID, "tracker_row": row.row, "tracker_status": row.status,
				"why": "Your tracker has this reference; the processor's report and our records don't."},
		})
		if err != nil {
			return nil, err
		}
		only = append(only, row.reference)
		summary.CasesOpened = append(summary.CasesOpened, CaseRef{ID: c.ID, Kind: c.Kind})
	}
	return only, nil
}

type problemRow struct {
	row      int
	problems []RowProblem
}

func rowsWithProblems(problems []RowProblem) []problemRow {
	var rows []problemRow
	for _, p := range problems {
		if len(rows) > 0 && rows[len(rows)-1].row == p.Row {
			rows[len(rows)-1].problems = append(rows[len(rows)-1].problems, p)
			continue
		}
		rows = append(rows, problemRow{row: p.Row, problems: []RowProblem{p}})
	}
	return rows
}

func countRows(problems []RowProblem) int { return len(rowsWithProblems(problems)) }

func truncate(text string, n int) string {
	if len(text) > n {
		return text[:n]
	}
	return text
}
