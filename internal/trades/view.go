package trades

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// Summary is one review in the queue.
type Summary struct {
	ID          uuid.UUID  `json:"id"`
	CustomerID  string     `json:"customer_id"`
	Status      string     `json:"status"`
	AssigneeID  *string    `json:"assignee_id"`
	OpenedAt    time.Time  `json:"opened_at"`
	Reasons     []string   `json:"reasons"` // From the latest run of the checks.
	Failing     bool       `json:"failing"` // Whether the latest run still fails.
	GroupID     uuid.UUID  `json:"group_id"`
	EscalatedTo *string    `json:"escalated_to"`
	SLADueAt    *time.Time `json:"sla_due_at"`
	// Escalated and past its SLA with no decision: the risk lead sees it. It stays open.
	Overdue bool    `json:"overdue"`
	Outcome *string `json:"outcome"`
}

func summaryOf(r db.TradeReview, c db.Case, run *db.TradeCheckRun, now time.Time) Summary {
	s := Summary{ID: r.ID, CustomerID: r.CustomerID, Status: c.Status, AssigneeID: c.AssigneeID, OpenedAt: r.OpenedAt,
		Reasons: []string{}, GroupID: r.GroupID, EscalatedTo: r.EscalatedTo, Outcome: r.Outcome}
	if r.SlaDueAt.Valid {
		s.SLADueAt = &r.SlaDueAt.Time
		s.Overdue = c.Status == "escalated" && now.After(r.SlaDueAt.Time)
	}
	if run != nil {
		s.Failing = run.Failed
		var results []Result
		if json.Unmarshal(run.Results, &results) == nil {
			for _, result := range results {
				for _, reason := range result.Reasons {
					s.Reasons = appendUnique(s.Reasons, reason.Code)
				}
			}
		}
	}
	return s
}

// List is the queue: open (opened, under review, escalated), overdue escalations, decided, or all.
func List(ctx context.Context, q *db.Queries, state string, now time.Time) ([]Summary, error) {
	statuses := map[string][]string{
		"open": {"opened", "under_review", "escalated"}, "overdue": {"escalated"}, "decided": {"decided"},
		"all": {"opened", "under_review", "escalated", "decided"},
	}[state]
	if statuses == nil {
		return nil, domain.Invalid(domain.Problem{Field: "state", Code: "invalid_state", Message: "open, overdue, decided or all."})
	}
	rows, err := q.ListTradeReviews(ctx, statuses)
	if err != nil {
		return nil, err
	}
	out := []Summary{}
	for _, row := range rows {
		run, err := store.Optional(q.LatestTradeCheckRun(ctx, row.TradeReview.ID))
		if err != nil {
			return nil, err
		}
		s := summaryOf(row.TradeReview, row.Case, run, now)
		if state == "overdue" && !s.Overdue {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// TradeRow is a trade in the evidence package, with its market.
type TradeRow struct {
	ID           string    `json:"id"`
	CustomerID   string    `json:"customer_id"`
	MarketID     string    `json:"market_id"`
	Market       string    `json:"market"`
	MarketType   string    `json:"market_type"`
	MarketStatus string    `json:"market_status"`
	Side         string    `json:"side"`
	StakeCents   int64     `json:"stake_cents"`
	Price        float64   `json:"price"`
	PlacedAt     time.Time `json:"placed_at"`
	PromoID      *string   `json:"promo_id"`
	Cited        bool      `json:"cited"` // A failing check names it.
}

// Terms is a promo version in the evidence package.
type Terms struct {
	PromoID             string    `json:"promo_id"`
	Version             int32     `json:"version"`
	Name                string    `json:"name"`
	TurnoverMultiple    float64   `json:"turnover_multiple"`
	EligibleMarketTypes []string  `json:"eligible_market_types"`
	MinPrice            float64   `json:"min_price"`
	EffectiveFrom       time.Time `json:"effective_from"`
}

// CheckRun is one run of the checks, as recorded.
type CheckRun struct {
	ID            int64     `json:"id"`
	RanAt         time.Time `json:"ran_at"`
	Trigger       string    `json:"trigger"`
	PolicyVersion int32     `json:"policy_version"`
	Failed        bool      `json:"failed"`
	Results       []Result  `json:"results"`
}

// Bonus is a promo bonus the reviewer may void.
type Bonus struct {
	ID          string    `json:"id"`
	PromoID     string    `json:"promo_id"`
	AmountCents int64     `json:"amount_cents"`
	Status      string    `json:"status"`
	GrantedAt   time.Time `json:"granted_at"`
}

// Member is another linked customer's review in the same group.
type Member struct {
	CaseID     uuid.UUID `json:"case_id"`
	CustomerID string    `json:"customer_id"`
	Status     string    `json:"status"`
	Reasons    []string  `json:"reasons"`
}

// Notice is an escalation notice and where its delivery stands.
type Notice struct {
	Channel   string     `json:"channel"`
	Text      string     `json:"text"`
	Attempts  int32      `json:"attempts"`
	LastError *string    `json:"last_error"`
	SentAt    *time.Time `json:"sent_at"`
}

// Detail is a review's page: the evidence package, the history of runs, the group, and what the
// reviewer can act on.
type Detail struct {
	Case           cases.Case `json:"case"`
	Review         Summary    `json:"review"`
	EscalatedBy    *string    `json:"escalated_by"`
	EscalatedAt    *time.Time `json:"escalated_at"`
	EscalationNote *string    `json:"escalation_note"`
	DecidedBy      *string    `json:"decided_by"`
	DecidedAt      *time.Time `json:"decided_at"`
	DecisionNote   *string    `json:"decision_note"`
	Latest         *CheckRun  `json:"latest"`
	Runs           []CheckRun `json:"runs"`
	Trades         []TradeRow `json:"trades"`
	Terms          []Terms    `json:"terms"`
	Bonuses        []Bonus    `json:"bonuses"`
	// Every review in the group, this one included, and every opposing pair they cite: the shared
	// evidence view for linked accounts.
	Group       []Member         `json:"group"`
	SharedPairs []map[string]any `json:"shared_pairs"`
	Notices     []Notice         `json:"notices"`
	OpsOwners   []string         `json:"ops_owners"`
}

// Detailed is one review's page; nil if the ID isn't a trade review.
func Detailed(ctx context.Context, q *db.Queries, id uuid.UUID, now time.Time) (*Detail, error) {
	row, err := store.Optional(q.GetTradeReview(ctx, id))
	if err != nil || row == nil {
		return nil, err
	}
	r, c := row.TradeReview, row.Case
	runs, err := q.TradeCheckRuns(ctx, id)
	if err != nil {
		return nil, err
	}
	d := &Detail{Case: cases.View(c), EscalatedBy: r.EscalatedBy, EscalationNote: r.EscalationNote, DecidedBy: r.DecidedBy,
		DecisionNote: r.DecisionNote, Runs: []CheckRun{}, Trades: []TradeRow{}, Terms: []Terms{}, Bonuses: []Bonus{},
		Group: []Member{}, SharedPairs: []map[string]any{}, Notices: []Notice{}, OpsOwners: []string{}}
	if r.EscalatedAt.Valid {
		d.EscalatedAt = &r.EscalatedAt.Time
	}
	if r.DecidedAt.Valid {
		d.DecidedAt = &r.DecidedAt.Time
	}
	var latestRow *db.TradeCheckRun
	for i := len(runs) - 1; i >= 0; i-- {
		run := CheckRun{ID: runs[i].ID, RanAt: runs[i].RanAt, Trigger: runs[i].Trigger, PolicyVersion: runs[i].PolicyVersion, Failed: runs[i].Failed}
		_ = json.Unmarshal(runs[i].Results, &run.Results)
		d.Runs = append(d.Runs, run) // Newest first.
	}
	if len(runs) > 0 {
		latestRow = &runs[len(runs)-1]
		d.Latest = &d.Runs[0]
	}
	d.Review = summaryOf(r, c, latestRow, now)
	cited := map[string]bool{}
	if d.Latest != nil {
		for _, result := range d.Latest.Results {
			for _, reason := range result.Reasons {
				for _, t := range reason.TradeIDs {
					cited[t] = true
				}
			}
		}
	}
	p, err := Active(ctx, q)
	if err != nil {
		return nil, err
	}
	in, err := load(ctx, q, r.CustomerID, p, now)
	if err != nil {
		return nil, err
	}
	rows := unique(in.Trades, in.PromoTrades)
	for _, t := range in.LinkedTrades {
		if cited[t.ID] {
			rows = append(rows, t)
		}
	}
	for _, t := range rows {
		m := in.Markets[t.MarketID]
		d.Trades = append(d.Trades, TradeRow{ID: t.ID, CustomerID: t.CustomerID, MarketID: t.MarketID, Market: m.Name, MarketType: m.MarketType,
			MarketStatus: m.Status, Side: t.Side, StakeCents: t.StakeCents, Price: Price(t.PriceBp), PlacedAt: t.PlacedAt, PromoID: t.PromoID, Cited: cited[t.ID]})
	}
	for _, promo := range sortedKeys(in.Terms) {
		for _, v := range in.Terms[promo] {
			d.Terms = append(d.Terms, termsOf(v))
		}
	}
	for _, b := range in.Bonuses {
		d.Bonuses = append(d.Bonuses, Bonus{ID: b.ID, PromoID: *b.PromoID, AmountCents: b.AmountCents, Status: b.Status, GrantedAt: b.GrantedAt})
	}
	seenPairs := map[string]bool{} // Each pair once: both customers' reviews cite it.
	members, err := q.TradeReviewsInGroup(ctx, r.GroupID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		run, err := store.Optional(q.LatestTradeCheckRun(ctx, m.TradeReview.ID))
		if err != nil {
			return nil, err
		}
		s := summaryOf(m.TradeReview, m.Case, run, now)
		d.Group = append(d.Group, Member{CaseID: s.ID, CustomerID: s.CustomerID, Status: s.Status, Reasons: s.Reasons})
		if run == nil {
			continue
		}
		var results []Result
		_ = json.Unmarshal(run.Results, &results)
		for _, result := range results {
			if result.Check != CheckOpposing {
				continue
			}
			pairs, _ := result.Evidence["pairs"].([]any)
			for _, pair := range pairs {
				p, ok := pair.(map[string]any)
				if !ok {
					continue
				}
				ids := []string{fmt.Sprint(p["trade_id"]), fmt.Sprint(p["linked_trade_id"])}
				slices.Sort(ids)
				if key := ids[0] + "|" + ids[1]; !seenPairs[key] {
					seenPairs[key] = true
					p["customer_id"] = m.TradeReview.CustomerID
					d.SharedPairs = append(d.SharedPairs, p)
				}
			}
		}
	}
	notices, err := q.CaseTradeNotifications(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, n := range notices {
		notice := Notice{Channel: n.Channel, Text: n.Text, Attempts: n.Attempts, LastError: n.LastError}
		if n.SentAt.Valid {
			notice.SentAt = &n.SentAt.Time
		}
		d.Notices = append(d.Notices, notice)
	}
	owners, err := q.UsersWithRole(ctx, domain.RoleOpsAdmin)
	if err != nil {
		return nil, err
	}
	for _, o := range owners {
		d.OpsOwners = append(d.OpsOwners, o.ID)
	}
	slices.Sort(d.OpsOwners)
	return d, nil
}

func termsOf(v db.PromoVersion) Terms {
	return Terms{PromoID: v.PromoID, Version: v.Version, Name: v.Name, TurnoverMultiple: float64(v.TurnoverMultipleX100) / 100,
		EligibleMarketTypes: v.EligibleMarketTypes, MinPrice: Price(v.MinPriceBp), EffectiveFrom: v.EffectiveFrom}
}

// AllTerms is every promo version, oldest first per promo, for the trade rules page.
func AllTerms(ctx context.Context, q *db.Queries) ([]Terms, error) {
	rows, err := q.ListPromoVersions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Terms, 0, len(rows))
	for _, v := range rows {
		out = append(out, termsOf(v))
	}
	return out, nil
}
