package agent

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Label is what every suggestion is shown as: it is advice beside the recommendation, never it.
const Label = "agent suggestion"

// Cite is a cited record, as the page links it.
type Cite struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// ShownClaim is a claim that passed the checks, with its citations.
type ShownClaim struct {
	Text  string `json:"text"`
	Cites []Cite `json:"cites"`
}

// Suggestion is the latest run on a case, as the case page shows it.
type Suggestion struct {
	Label        string       `json:"label"`
	RunID        int64        `json:"run_id"`
	State        string       `json:"state"` // running, done, fallback
	Reason       *string      `json:"reason"`
	Model        *string      `json:"model"`
	Summary      *string      `json:"summary"`
	Template     bool         `json:"template"` // The summary is the template, not the model's words.
	Claims       []ShownClaim `json:"claims"`
	ReplyDraft   *string      `json:"reply_draft"`
	Proposal     *Proposal    `json:"proposal"`
	Dropped      []Dropped    `json:"dropped"`
	Stale        bool         `json:"stale"` // The evidence changed since: re-run it for a fresh one.
	CostMicroUSD int64        `json:"cost_microusd"`
	StartedAt    time.Time    `json:"started_at"`
	FinishedAt   *time.Time   `json:"finished_at"`
}

// Suggest is the case's latest suggestion, nil when the agent hasn't run on it (or doesn't run on
// its type). Staleness compares the evidence now with what the run read.
func Suggest(ctx context.Context, q *db.Queries, caseID uuid.UUID, now time.Time) (*Suggestion, error) {
	run, err := store.Optional(q.LatestAgentRun(ctx, caseID))
	if err != nil || run == nil {
		return nil, err
	}
	s := &Suggestion{Label: Label, RunID: run.ID, State: run.State, Reason: run.Reason, Model: run.Model, Summary: run.Summary,
		Template: run.Template, Claims: []ShownClaim{}, ReplyDraft: run.ReplyDraft, Dropped: []Dropped{}, CostMicroUSD: run.CostMicrousd,
		StartedAt: run.StartedAt}
	if run.FinishedAt.Valid {
		s.FinishedAt = &run.FinishedAt.Time
	}
	var claims []Claim
	_ = json.Unmarshal(run.Claims, &claims)
	_ = json.Unmarshal(run.Dropped, &s.Dropped)
	if run.Proposal != nil {
		_ = json.Unmarshal(run.Proposal, &s.Proposal)
	}
	pkg, err := Gather(ctx, q, caseID, now)
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{}
	if pkg != nil {
		s.Stale = pkg.Hash() != run.EvidenceHash
		for _, r := range pkg.Records {
			kinds[r.ID] = r.Kind
		}
	}
	if s.Proposal != nil && pkg != nil && !slices.Contains(pkg.Allowed, s.Proposal.Action) {
		s.Dropped = append(s.Dropped, Dropped{Kind: "proposal", Text: s.Proposal.Action + ": " + s.Proposal.Why,
			Reason: "out_of_procedure", Detail: "harsher than the checks recommend, or no longer allowed here"})
		s.Proposal = nil
	}
	for _, c := range claims {
		shown := ShownClaim{Text: c.Text, Cites: []Cite{}}
		for _, id := range c.Cites {
			shown.Cites = append(shown.Cites, Cite{ID: id, Kind: kinds[id]})
		}
		s.Claims = append(s.Claims, shown)
	}
	return s, nil
}

// TimeGroup is analyst time for one group of decided cases.
type TimeGroup struct {
	Cases         int      `json:"cases"`
	MedianMinutes *float64 `json:"median_minutes"`
}

// Metrics is the agent's month: spend against the cap, runs by outcome, what was dropped, and
// analyst time from opening to decision with and without a suggestion ready.
type Metrics struct {
	Model          string         `json:"model"`
	MonthStart     time.Time      `json:"month_start"`
	SpentMicroUSD  int64          `json:"spent_microusd"`
	BudgetMicroUSD int64          `json:"budget_microusd"`
	OverBudget     bool           `json:"over_budget"`
	Runs           []RunCount     `json:"runs"`
	Dropped        int64          `json:"dropped"`
	WithAgent      TimeGroup      `json:"with_agent"`
	WithoutAgent   TimeGroup      `json:"without_agent"`
	ByType         map[string]int `json:"decided_by_type"`
}

type RunCount struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	Runs   int64  `json:"runs"`
}

func Measure(ctx context.Context, q *db.Queries, model string, budget int64, now time.Time) (Metrics, error) {
	since := MonthStart(now)
	m := Metrics{Model: model, MonthStart: since, BudgetMicroUSD: budget, Runs: []RunCount{}, ByType: map[string]int{}}
	var err error
	if m.SpentMicroUSD, err = q.AgentSpendSince(ctx, since); err != nil {
		return m, err
	}
	m.OverBudget = budget <= 0 || m.SpentMicroUSD >= budget
	counts, err := q.AgentRunCountsSince(ctx, since)
	if err != nil {
		return m, err
	}
	for _, c := range counts {
		m.Runs = append(m.Runs, RunCount{State: c.State, Reason: c.Reason, Runs: c.Runs})
	}
	if m.Dropped, err = q.AgentDroppedSince(ctx, since); err != nil {
		return m, err
	}
	window := now.Add(-30 * 24 * time.Hour)
	withdrawals, err := q.WithdrawalDecisionTimesSince(ctx, window)
	if err != nil {
		return m, err
	}
	resolved, err := q.ResolutionTimesSince(ctx, window)
	if err != nil {
		return m, err
	}
	var with, without []float64
	add := func(caseType string, opened, decided time.Time, withAgent bool) {
		m.ByType[caseType]++
		minutes := decided.Sub(opened).Minutes()
		if withAgent {
			with = append(with, minutes)
		} else {
			without = append(without, minutes)
		}
	}
	for _, d := range withdrawals {
		add(d.CaseType, d.OpenedAt, d.DecidedAt, d.WithAgent)
	}
	for _, d := range resolved {
		add(d.CaseType, d.OpenedAt, d.DecidedAt, d.WithAgent)
	}
	m.WithAgent, m.WithoutAgent = group(with), group(without)
	return m, nil
}

func group(minutes []float64) TimeGroup {
	g := TimeGroup{Cases: len(minutes)}
	if len(minutes) == 0 {
		return g
	}
	slices.Sort(minutes)
	median := minutes[len(minutes)/2]
	if len(minutes)%2 == 0 {
		median = (minutes[len(minutes)/2-1] + minutes[len(minutes)/2]) / 2
	}
	g.MedianMinutes = &median
	return g
}
