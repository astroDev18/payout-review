// Package unknowns groups the cases held by an unrecognised value by their cause (the field and
// the word), so each cause is investigated once, and gives one case the evidence for its cause:
// when the word was first seen, how many other cases carry it, and the record's previous status.
package unknowns

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
)

// Cause is one field and word, and the open cases it holds.
type Cause struct {
	Field     string      `json:"field"`
	Value     string      `json:"value"`
	Cases     int         `json:"cases"`
	Customers int         `json:"customers"`
	FirstSeen time.Time   `json:"first_seen"` // When the word first appeared, or the oldest case's opening.
	CaseIDs   []uuid.UUID `json:"case_ids"`   // Oldest first, up to 500.
}

// Evidence is one unrecognised value on one case, with its cause.
type Evidence struct {
	Field         string     `json:"field"`
	Value         string     `json:"value"`
	Record        string     `json:"record"`
	FirstSeen     time.Time  `json:"first_seen"`
	OtherCases    int        `json:"other_cases"` // Other open cases with the same field and word.
	Previous      *string    `json:"previous_status"`
	PreviousSince *time.Time `json:"previous_since"`
}

type found struct {
	caseID   uuid.UUID
	customer string
	opened   time.Time
	field    string
	value    string
	record   string
}

// historySubject is the status_history subject for a field, where history is kept.
var historySubject = map[string]string{
	"kyc status": "kyc", "account status": "account", "deposit status": "deposit", "bet status": "bet",
	"bonus status": "bonus", "risk alert status": "risk_alert",
}

// Older recommendations carry only the sentence: these read the field and record back from it.
var sentence = regexp.MustCompile(`^(.+?) is "(.*)", a value this service doesn't recognize`)
var legacy = []struct {
	pattern *regexp.Regexp
	field   string
	kind    string
}{
	{regexp.MustCompile(`^Bet (\S+) status$`), "bet status", "bet"},
	{regexp.MustCompile(`^Bonus (\S+) status$`), "bonus status", "bonus"},
	{regexp.MustCompile(`^Risk alert (\S+) status$`), "risk alert status", "risk_alert"},
	{regexp.MustCompile(`^Payout method (\S+) kind$`), "payout method kind", "payment_method"},
	{regexp.MustCompile(`^Payout method (\S+) holder type$`), "payout method holder type", "payment_method"},
	{regexp.MustCompile(`^Ledger entry (\S+) kind$`), "ledger entry kind", "ledger"},
	{regexp.MustCompile(`^Deposit (\S+) .*: status$`), "deposit status", "deposit"},
}

func fromReason(r investigation.Reason, customer string) (field, value, record string) {
	if r.Field != "" {
		return r.Field, r.Value, r.Record
	}
	m := sentence.FindStringSubmatch(r.Message)
	if m == nil {
		return "unrecognised value", "", ""
	}
	what, value := m[1], m[2]
	for _, l := range legacy {
		if id := l.pattern.FindStringSubmatch(what); id != nil {
			return l.field, value, l.kind + ":" + id[1]
		}
	}
	switch what {
	case "KYC status":
		return "kyc status", value, "customer:" + customer
	case "Account status":
		return "account status", value, "customer:" + customer
	}
	return strings.ToLower(what), value, ""
}

func scan(ctx context.Context, q *db.Queries) ([]found, error) {
	rows, err := q.OpenCasesWithUnrecognized(ctx)
	if err != nil {
		return nil, err
	}
	var out []found
	for _, row := range rows {
		var checks []investigation.CheckResult
		if err := json.Unmarshal(row.Checks, &checks); err != nil {
			return nil, fmt.Errorf("case %s checks: %w", row.ID, err)
		}
		for _, check := range checks {
			for _, r := range check.Reasons {
				if r.Code != investigation.ReasonUnrecognizedState {
					continue
				}
				field, value, record := fromReason(r, deref(row.CustomerID))
				out = append(out, found{row.ID, deref(row.CustomerID), row.OpenedAt, field, value, record})
			}
		}
	}
	return out, nil
}

func firstSeen(ctx context.Context, q *db.Queries, field, value string, fallback time.Time) (time.Time, error) {
	subject, ok := historySubject[field]
	if !ok {
		return fallback, nil
	}
	t, err := q.FirstSeenStatus(ctx, db.FirstSeenStatusParams{Subject: subject, Status: value})
	if err != nil || t.IsZero() {
		return fallback, err
	}
	return t, nil
}

// Causes is every cause holding open cases, the most cases first.
func Causes(ctx context.Context, q *db.Queries) ([]Cause, error) {
	all, err := scan(ctx, q)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Cause{}
	customers := map[string]map[string]bool{}
	var order []string
	for _, f := range all {
		key := f.field + "\x00" + f.value
		c := byKey[key]
		if c == nil {
			c = &Cause{Field: f.field, Value: f.value, FirstSeen: f.opened, CaseIDs: []uuid.UUID{}}
			byKey[key], customers[key] = c, map[string]bool{}
			order = append(order, key)
		}
		if slices.Contains(c.CaseIDs, f.caseID) {
			continue // One case can carry the word on several records: it counts once.
		}
		c.Cases++
		customers[key][f.customer] = true
		if len(c.CaseIDs) < 500 {
			c.CaseIDs = append(c.CaseIDs, f.caseID)
		}
	}
	out := make([]Cause, 0, len(order))
	for _, key := range order {
		c := byKey[key]
		c.Customers = len(customers[key])
		if c.FirstSeen, err = firstSeen(ctx, q, c.Field, c.Value, c.FirstSeen); err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	slices.SortStableFunc(out, func(a, b Cause) int { return b.Cases - a.Cases })
	return out, nil
}

// ForCase is the evidence for each unrecognised value on one case.
func ForCase(ctx context.Context, q *db.Queries, caseID uuid.UUID) ([]Evidence, error) {
	all, err := scan(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []Evidence{}
	for _, f := range all {
		if f.caseID != caseID {
			continue
		}
		e := Evidence{Field: f.field, Value: f.value, Record: f.record}
		others := map[uuid.UUID]bool{}
		earliest := f.opened
		for _, g := range all {
			if g.field == f.field && g.value == f.value {
				if g.caseID != caseID {
					others[g.caseID] = true
				}
				if g.opened.Before(earliest) {
					earliest = g.opened
				}
			}
		}
		e.OtherCases = len(others)
		if e.FirstSeen, err = firstSeen(ctx, q, f.field, f.value, earliest); err != nil {
			return nil, err
		}
		if subject, ok := historySubject[f.field]; ok && f.record != "" {
			_, id, _ := strings.Cut(f.record, ":")
			history, err := q.StatusHistoryOf(ctx, db.StatusHistoryOfParams{Subject: subject, SubjectID: id})
			if err != nil {
				return nil, err
			}
			for _, h := range history {
				if h.Status != f.value {
					status, since := h.Status, h.Since
					e.Previous, e.PreviousSince = &status, &since
					break
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
