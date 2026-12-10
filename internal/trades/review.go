package trades

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/actions"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/recheck"
	"payoutreview/internal/store"
)

// Worker is the system actor that runs the checks.
var Worker = lifecycle.Actor{ID: domain.ActorTrades}

// MaxLinkedPerRun bounds how many linked customers one run pulls in beyond those with new trades
// (who are always all checked). A larger ring is checked in pieces as each member's trades arrive.
const MaxLinkedPerRun = 50

// Env is what a trade review action needs. Policy and Narrator re-check withdrawals when a review
// opens or is decided.
type Env struct {
	Q        *db.Queries
	Now      time.Time
	Actor    lifecycle.Actor
	Role     domain.Role
	Policy   func(context.Context) (investigation.Policy, error)
	Narrator investigation.Narrator
	// The Slack channel escalation notices go to.
	Channel string
}

func (e Env) recheckWithdrawals(ctx context.Context, customerID, trigger string) error {
	_, err := recheck.Customer(ctx, recheck.Env{Q: e.Q, Now: e.Now, Actor: e.Actor, Policy: e.Policy, Narrator: e.Narrator}, customerID, trigger)
	return err
}

// load reads what the checks need for one customer.
func load(ctx context.Context, q *db.Queries, customerID string, p Policy, now time.Time) (Input, error) {
	in := Input{CustomerID: customerID, Policy: p, Now: now, Markets: map[string]db.Market{}, Terms: map[string][]db.PromoVersion{}, Linked: map[string][]string{}}
	var err error
	since := now.Add(-time.Duration(p.LookbackDays) * 24 * time.Hour)
	if in.Trades, err = q.CustomerTradesSince(ctx, db.CustomerTradesSinceParams{CustomerID: customerID, PlacedAt: since}); err != nil {
		return in, fmt.Errorf("load trades: %w", err)
	}
	if in.Bonuses, err = q.PromoBonuses(ctx, customerID); err != nil {
		return in, fmt.Errorf("load promo bonuses: %w", err)
	}
	promos := []string{}
	for _, b := range in.Bonuses {
		promos = appendUnique(promos, *b.PromoID)
	}
	for _, t := range in.Trades {
		if t.PromoID != nil {
			promos = appendUnique(promos, *t.PromoID)
		}
	}
	if len(promos) > 0 {
		if in.PromoTrades, err = q.CustomerPromoTrades(ctx, db.CustomerPromoTradesParams{CustomerID: customerID, PromoIds: promos}); err != nil {
			return in, fmt.Errorf("load promo trades: %w", err)
		}
		versions, err := q.PromoVersions(ctx, promos)
		if err != nil {
			return in, fmt.Errorf("load promo terms: %w", err)
		}
		for _, v := range versions {
			in.Terms[v.PromoID] = append(in.Terms[v.PromoID], v)
		}
	}
	if err := loadLinked(ctx, q, customerID, in.Linked); err != nil {
		return in, err
	}
	markets := []string{}
	for _, t := range unique(in.Trades, in.PromoTrades) {
		markets = appendUnique(markets, t.MarketID)
	}
	if len(in.Linked) > 0 && len(markets) > 0 {
		if in.LinkedTrades, err = q.TradesOnMarketsBy(ctx, db.TradesOnMarketsByParams{MarketIds: markets, CustomerIds: sortedKeys(in.Linked)}); err != nil {
			return in, fmt.Errorf("load linked trades: %w", err)
		}
	}
	for _, t := range in.LinkedTrades {
		markets = appendUnique(markets, t.MarketID)
	}
	rows, err := q.MarketsByID(ctx, markets)
	if err != nil {
		return in, fmt.Errorf("load markets: %w", err)
	}
	for _, m := range rows {
		in.Markets[m.ID] = m
	}
	return in, nil
}

func loadLinked(ctx context.Context, q *db.Queries, customerID string, linked map[string][]string) error {
	devices, err := q.LinkedByDevice(ctx, customerID)
	if err != nil {
		return fmt.Errorf("load linked devices: %w", err)
	}
	methods, err := q.LinkedByPaymentMethod(ctx, customerID)
	if err != nil {
		return fmt.Errorf("load linked payment methods: %w", err)
	}
	addresses, err := q.LinkedByAddress(ctx, customerID)
	if err != nil {
		return fmt.Errorf("load linked addresses: %w", err)
	}
	for via, ids := range map[string][]string{"device": devices, "payment method": methods, "address": addresses} {
		for _, id := range ids {
			linked[id] = appendUnique(linked[id], via)
		}
	}
	for id := range linked {
		slices.Sort(linked[id])
	}
	return nil
}

// Checked is what one run did.
type Checked struct {
	Customers int         `json:"customers_checked"`
	Opened    []uuid.UUID `json:"opened"`  // New trade review cases.
	Updated   []uuid.UUID `json:"updated"` // Open cases with a new run of the checks.
}

// Check runs the checks on these customers (those with new trades, or touched by a voided
// market) and on the linked customers opposite them. A failure opens a review, or adds a run to
// the open one; a pass adds a run to an open review but never closes it.
func (e Env) Check(ctx context.Context, customers []string, trigger string) (Checked, error) {
	p, err := Active(ctx, e.Q)
	if err != nil {
		return Checked{}, err
	}
	results := map[string]Checks{}
	queue := slices.Clone(customers)
	slices.Sort(queue)
	direct := map[string]bool{}
	for _, id := range customers {
		direct[id] = true
	}
	linked := 0
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if _, done := results[id]; done {
			continue
		}
		if !direct[id] {
			if linked >= MaxLinkedPerRun {
				continue
			}
			linked++
		}
		in, err := load(ctx, e.Q, id, p, e.Now)
		if err != nil {
			return Checked{}, err
		}
		checks := Run(in)
		results[id] = checks
		for _, other := range checks.Involved {
			if _, done := results[other]; !done {
				queue = append(queue, other)
			}
		}
	}
	out := Checked{Customers: len(results), Opened: []uuid.UUID{}, Updated: []uuid.UUID{}}
	for _, group := range groups(results) {
		if err := e.record(ctx, group, results, p, trigger, &out); err != nil {
			return Checked{}, err
		}
	}
	return out, nil
}

// groups splits the checked customers into sets joined by opposing positions, so linked accounts
// flagged together share one group and one evidence view. Each set is sorted; so is the list.
func groups(results map[string]Checks) [][]string {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			parent[x] = x
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	for id, checks := range results {
		find(id)
		for _, other := range checks.Involved {
			if _, checked := results[other]; checked {
				parent[find(id)] = find(other)
			}
		}
	}
	sets := map[string][]string{}
	for _, id := range sortedKeys(results) {
		root := find(id)
		sets[root] = append(sets[root], id)
	}
	out := make([][]string, 0, len(sets))
	for _, root := range sortedKeys(sets) {
		out = append(out, sets[root])
	}
	slices.SortFunc(out, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	return out
}

func (e Env) record(ctx context.Context, group []string, results map[string]Checks, p Policy, trigger string, out *Checked) error {
	open := map[string]*db.TradeReview{}
	var groupID *uuid.UUID
	for _, id := range group {
		// One customer's reviews one at a time, so two batches can't both open one.
		if err := e.Q.LockKey(ctx, "trade-review|"+id); err != nil {
			return err
		}
		existing, err := store.Optional(e.Q.OpenTradeReviewForCustomer(ctx, id))
		if err != nil {
			return err
		}
		open[id] = existing
		if existing != nil && groupID == nil {
			groupID = &existing.GroupID
		}
	}
	if groupID == nil {
		fresh := uuid.New()
		groupID = &fresh
	}
	var caseIDs []uuid.UUID
	for _, id := range group {
		checks := results[id]
		review := open[id]
		if review == nil && !checks.Failed() {
			continue // Nothing found and nothing open: no case.
		}
		raw, _ := json.Marshal(checks.Results)
		if review == nil {
			caseID := uuid.New()
			if err := e.Q.InsertCase(ctx, db.InsertCaseParams{ID: caseID, CaseType: "trade_review", CustomerID: &id, Status: "opened", CreatedBy: e.Actor.ID, OpenedAt: e.Now}); err != nil {
				return err
			}
			if err := e.Q.InsertTradeReview(ctx, db.InsertTradeReviewParams{ID: caseID, CustomerID: id, GroupID: *groupID, OpenedAt: e.Now}); err != nil {
				return err
			}
			if err := lifecycle.Record(ctx, e.Q, caseID, e.Actor, domain.ActionOpened, map[string]any{"trigger": trigger, "reasons": reasonCodes(checks)}); err != nil {
				return err
			}
			review = &db.TradeReview{ID: caseID, CustomerID: id, GroupID: *groupID}
			out.Opened = append(out.Opened, caseID)
			// The open review holds the customer's withdrawals from now.
			if err := e.recheckWithdrawals(ctx, id, fmt.Sprintf("trade_review:%s:opened", caseID)); err != nil {
				return err
			}
		} else {
			out.Updated = append(out.Updated, review.ID)
		}
		_, err := e.Q.InsertTradeCheckRun(ctx, db.InsertTradeCheckRunParams{
			CaseID: review.ID, RanAt: e.Now, Trigger: trigger, PolicyVersion: p.Version, Failed: checks.Failed(), Results: raw,
		})
		if err != nil {
			return err
		}
		if err := lifecycle.Record(ctx, e.Q, review.ID, e.Actor, domain.ActionTradesChecked, map[string]any{
			"trigger": trigger, "failed": checks.Failed(), "reasons": reasonCodes(checks), "policy_version": p.Version,
		}); err != nil {
			return err
		}
		caseIDs = append(caseIDs, review.ID)
	}
	// Linked accounts' cases point at each other. One row per pair: the case page reads links in
	// both directions.
	for i, a := range caseIDs {
		for _, b := range caseIDs[i+1:] {
			if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: a, LinkedCaseID: b, Reason: "linked_account"}); err != nil {
				return err
			}
		}
	}
	return nil
}

func reasonCodes(c Checks) []string {
	codes := []string{}
	for _, r := range c.Results {
		for _, reason := range r.Reasons {
			codes = appendUnique(codes, reason.Code)
		}
	}
	return codes
}

func (e Env) loadReview(ctx context.Context, id uuid.UUID) (db.TradeReview, db.Case, error) {
	c, err := store.Optional(e.Q.GetCaseForUpdate(ctx, id))
	if err != nil {
		return db.TradeReview{}, db.Case{}, err
	}
	if c == nil || c.CaseType != "trade_review" {
		return db.TradeReview{}, db.Case{}, cases.NotYours()
	}
	row, err := e.Q.GetTradeReview(ctx, id)
	return row.TradeReview, *c, err
}

func isPerson(role domain.Role) bool {
	return role == domain.RoleReviewer || role == domain.RoleOpsAdmin || role == domain.RoleFinanceCompliance
}

// Claim takes an opened review to work it.
func (e Env) Claim(ctx context.Context, id uuid.UUID) (db.Case, error) {
	if !isPerson(e.Role) {
		return db.Case{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_review", Message: "Reviewers, ops and compliance review trades."})
	}
	if _, _, err := e.loadReview(ctx, id); err != nil {
		return db.Case{}, err
	}
	return cases.Claim(ctx, e.Q, id, e.Actor, e.Now)
}

// Escalation hands the review to a named ops owner.
type Escalation struct {
	OwnerID string `json:"owner_id"` // An ops admin, by name.
	Note    string `json:"note"`     // What the owner should look at.
}

// Escalate moves a review its reviewer is working to a named ops owner, with an SLA from the trade
// policy, and queues a Slack notice to them. The owner decides; nothing closes on its own.
func (e Env) Escalate(ctx context.Context, id uuid.UUID, x Escalation) (db.Case, error) {
	review, c, err := e.loadReview(ctx, id)
	if err != nil {
		return db.Case{}, err
	}
	if c.Status != "under_review" || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return db.Case{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_escalate", Message: "Claim the review first; its reviewer escalates it."})
	}
	note := strings.TrimSpace(x.Note)
	var problems []domain.Problem
	if note == "" || len(note) > 2000 {
		problems = append(problems, domain.Problem{Field: "note", Code: "note_required", Message: "Say what the ops owner should look at, in up to 2,000 characters."})
	}
	owner, err := store.Optional(e.Q.GetUser(ctx, strings.TrimSpace(x.OwnerID)))
	if err != nil {
		return db.Case{}, err
	}
	if owner == nil || owner.Role != domain.RoleOpsAdmin {
		problems = append(problems, domain.Problem{Field: "owner_id", Code: "not_an_ops_owner", Message: "Escalate to a named ops admin."})
	}
	if len(problems) > 0 {
		return db.Case{}, domain.Invalid(problems...)
	}
	p, err := Active(ctx, e.Q)
	if err != nil {
		return db.Case{}, err
	}
	due := e.Now.Add(time.Duration(p.EscalationSLAHours) * time.Hour)
	err = e.Q.RecordEscalation(ctx, db.RecordEscalationParams{
		ID: id, EscalatedTo: &owner.ID, EscalatedBy: &e.Actor.ID, EscalatedAt: pgtype.Timestamptz{Time: e.Now, Valid: true},
		EscalationNote: &note, SlaDueAt: pgtype.Timestamptz{Time: due, Valid: true},
	})
	if err != nil {
		return db.Case{}, err
	}
	if err := lifecycle.MoveCase(ctx, e.Q, &c, "escalated", &owner.ID, domain.ActionEscalated, map[string]any{
		"owner_id": owner.ID, "note": note, "sla_due_at": due, "sla_hours": p.EscalationSLAHours,
	}, e.Actor, e.Now); err != nil {
		return db.Case{}, err
	}
	run, err := store.Optional(e.Q.LatestTradeCheckRun(ctx, id))
	if err != nil {
		return db.Case{}, err
	}
	text := fmt.Sprintf("Trade review %s for customer %s escalated to %s by %s. Due by %s (%dh SLA). %s Reasons: %s. Open it: /app/trade-reviews/%s",
		id.String()[:8], review.CustomerID, owner.ID, e.Actor.ID, due.UTC().Format("2 Jan 15:04 UTC"), p.EscalationSLAHours, note, runReasons(run), id)
	return c, e.Q.InsertTradeNotification(ctx, db.InsertTradeNotificationParams{CaseID: id, Channel: e.Channel, Text: text, CreatedAt: e.Now})
}

func runReasons(run *db.TradeCheckRun) string {
	if run == nil {
		return "none recorded"
	}
	var results []Result
	if json.Unmarshal(run.Results, &results) != nil {
		return "unreadable"
	}
	codes := []string{}
	for _, r := range results {
		for _, reason := range r.Reasons {
			codes = appendUnique(codes, reason.Code)
		}
	}
	if len(codes) == 0 {
		return "none (the latest checks passed)"
	}
	return strings.Join(codes, ", ")
}

// Decision closes a review: no action, void a promo (one of the customer's promo bonuses), or
// propose a restriction. The last two only propose an account action, approved by someone else.
type Decision struct {
	Outcome string  `json:"outcome"` // no_action, void_promo, restrict_proposed
	BonusID *string `json:"bonus_id"`
	Note    string  `json:"note"`
}

// Decided is what the decision did.
type Decided struct {
	Outcome  string            `json:"outcome"`
	Proposal *actions.Proposed `json:"proposal"`
}

// Decide records the owner's decision: the reviewer while under review, or the named ops owner
// once escalated. An action-taking outcome proposes it through account actions; nothing is
// applied here. The customer's withdrawals are re-checked once the hold lifts.
func (e Env) Decide(ctx context.Context, id uuid.UUID, d Decision) (Decided, error) {
	review, c, err := e.loadReview(ctx, id)
	if err != nil {
		return Decided{}, err
	}
	if (c.Status != "under_review" && c.Status != "escalated") || c.AssigneeID == nil || *c.AssigneeID != e.Actor.ID {
		return Decided{}, domain.Conflict(domain.Problem{Field: "status", Code: "not_yours_to_decide",
			Message: "Only the review's owner decides it: its reviewer, or the ops owner once escalated."})
	}
	note := strings.TrimSpace(d.Note)
	if note == "" || len(note) > 2000 {
		return Decided{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say what you found and why, in up to 2,000 characters."})
	}
	out := Decided{Outcome: d.Outcome}
	var action string
	switch d.Outcome {
	case "no_action":
		if d.BonusID != nil {
			return Decided{}, domain.Invalid(domain.Problem{Field: "bonus_id", Code: "bonus_not_allowed", Message: "Only void_promo takes a bonus."})
		}
	case "void_promo":
		action = "void_promo"
	case "restrict_proposed":
		action = "restrict"
		if d.BonusID != nil {
			return Decided{}, domain.Invalid(domain.Problem{Field: "bonus_id", Code: "bonus_not_allowed", Message: "Only void_promo takes a bonus."})
		}
	default:
		return Decided{}, domain.Invalid(domain.Problem{Field: "outcome", Code: "invalid_outcome", Message: "no_action, void_promo or restrict_proposed."})
	}
	if action != "" {
		proposed, err := actions.Env{Q: e.Q, Now: e.Now, Actor: e.Actor, Role: e.Role, Mode: "api"}.Propose(ctx, actions.Proposal{
			FromCaseID: id, Action: action, BonusID: d.BonusID, Reason: "Trade review: " + note,
		})
		if err != nil {
			return Decided{}, err
		}
		if proposed.Outcome == "refused" {
			return Decided{}, domain.Conflict(domain.Problem{Field: "outcome", Code: "action_refused", Message: proposed.Message})
		}
		out.Proposal = &proposed
		if proposed.Outcome == "already_proposed" {
			// The same action was already open from another case; link it here too, so the guard
			// (and the reader) sees this review's action.
			if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: *proposed.ActionID, LinkedCaseID: id, Reason: "proposed_from"}); err != nil {
				return Decided{}, err
			}
		}
	}
	err = e.Q.RecordTradeDecision(ctx, db.RecordTradeDecisionParams{
		ID: id, Outcome: &d.Outcome, DecidedBy: &e.Actor.ID, DecidedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}, DecisionNote: &note,
	})
	if err != nil {
		return Decided{}, err
	}
	if _, err := e.Q.InsertCaseResolution(ctx, db.InsertCaseResolutionParams{
		CaseID: id, Outcome: "decided", Note: note, ResolvedBy: e.Actor.ID, ResolvedAt: e.Now, Opening: c.Opening,
	}); err != nil {
		return Decided{}, err
	}
	details := map[string]any{"outcome": d.Outcome, "note": note, "bonus_id": d.BonusID}
	if out.Proposal != nil {
		details["action_id"] = out.Proposal.ActionID
	}
	if err := lifecycle.MoveCase(ctx, e.Q, &c, "decided", c.AssigneeID, domain.ActionDecided, details, e.Actor, e.Now); err != nil {
		return Decided{}, err
	}
	return out, e.recheckWithdrawals(ctx, review.CustomerID, fmt.Sprintf("trade_review:%s:decided", id))
}
