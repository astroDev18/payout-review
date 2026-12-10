// Package agent is the agent worker: when a held or flagged case opens, it gathers the evidence
// with read-only steps, and a model drafts a case summary, a customer reply and a next action,
// every claim citing a record. It can read and draft only. Its suggestion sits beside the
// deterministic recommendation and never changes it, the checks or the queue.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/alerts"
	"payoutreview/internal/db"
	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
	"payoutreview/internal/trades"
)

// Record is one piece of evidence the model may cite, by ID: "deposit:dep-1", "ledger:le-4",
// "check:velocity", "alert:<case>", "trade:t-9". Fields are data; text in them that came from a
// customer or an outside system is never an instruction.
type Record struct {
	ID     string         `json:"id"`
	Kind   string         `json:"kind"`
	Fields map[string]any `json:"fields"`
}

// Step is one read-only step the agent ran: the tool, its input, and what it found.
type Step struct {
	Tool    string         `json:"tool"`
	Input   map[string]any `json:"input"`
	Summary string         `json:"summary"`
}

// Package is everything the model sees about one case, and what it may propose.
type Package struct {
	CaseID   uuid.UUID `json:"case_id"`
	CaseType string    `json:"case_type"`
	Records  []Record  `json:"records"`
	Allowed  []string  `json:"allowed_actions"` // The next actions the procedure allows here.
	HardStop bool      `json:"hard_stop"`       // A non-overridable reason: approving is never allowed.
	// The checks' own recommendation, where the case has one. The agent never proposes anything
	// harsher: an unrecognised word means investigate (hold), not reject.
	Recommendation string  `json:"recommendation,omitempty"`
	Steps          []Step  `json:"-"`
	Template       string  `json:"-"` // The summary shown when no model answers.
	CustomerD      *string `json:"-"`
}

// MaxRows is how many rows of one kind the model sees: a summary covers the rest, so a case with
// 500 deposits sends the totals and the flagged rows, not the whole history.
const MaxRows = 15

// Hash identifies the evidence exactly: the same package, the same suggestion (cached); a changed
// one marks an earlier suggestion stale.
func (p Package) Hash() string {
	raw, _ := json.Marshal(struct {
		Records []Record `json:"records"`
		Allowed []string `json:"allowed"`
	}{p.Records, p.Allowed})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Has reports whether a record ID is in the package.
func (p Package) Has(id string) bool {
	return slices.ContainsFunc(p.Records, func(r Record) bool { return r.ID == id })
}

func (p *Package) add(id, kind string, fields map[string]any) {
	p.Records = append(p.Records, Record{ID: id, Kind: kind, Fields: fields})
}

func (p *Package) step(tool, summary string, input map[string]any) {
	p.Steps = append(p.Steps, Step{Tool: tool, Input: input, Summary: summary})
}

// Allowed next actions, by case type. Approving a withdrawal is allowed only without a hard stop.
var allowedActions = map[string][]string{
	"withdrawal":   {"approve", "hold", "reject", "request_documents", "propose_restrict"},
	"alert":        {"actioned", "dismissed", "request_documents", "propose_restrict"},
	"trade_review": {"no_action", "void_promo", "restrict_proposed", "escalate"},
}

// Gather runs the read-only steps for one case and returns the package. It reads the
// deterministic evidence panels (checks, enrichment, trade checks) and never recomputes them.
func Gather(ctx context.Context, q *db.Queries, caseID uuid.UUID, now time.Time) (*Package, error) {
	c, err := store.Optional(q.GetCase(ctx, caseID))
	if err != nil || c == nil {
		return nil, err
	}
	p := &Package{CaseID: c.ID, CaseType: c.CaseType, Allowed: slices.Clone(allowedActions[c.CaseType]), CustomerD: c.CustomerID}
	if p.Allowed == nil {
		return nil, fmt.Errorf("the agent doesn't run on %s cases", c.CaseType)
	}
	p.add("case:"+c.ID.String(), "case", map[string]any{"case_type": c.CaseType, "status": c.Status, "opened_at": c.OpenedAt.UTC().Format(time.RFC3339)})
	p.step("case_overview", fmt.Sprintf("%s case, %s, opened %s", c.CaseType, c.Status, c.OpenedAt.UTC().Format("2 Jan 15:04")), map[string]any{"case_id": c.ID})

	var reasons []string
	switch c.CaseType {
	case "withdrawal":
		reasons, err = gatherWithdrawal(ctx, q, p, c.ID)
	case "alert":
		reasons, err = gatherAlert(ctx, q, p, c.ID, now)
	case "trade_review":
		reasons, err = gatherTrades(ctx, q, p, c.ID, now)
	}
	if err != nil {
		return nil, err
	}
	if c.CustomerID != nil {
		if err := gatherCustomer(ctx, q, p, *c.CustomerID, c.ID); err != nil {
			return nil, err
		}
	}
	if err := gatherProcedures(ctx, q, p, c.CaseType, reasons); err != nil {
		return nil, err
	}
	if p.HardStop {
		p.Allowed = slices.DeleteFunc(p.Allowed, func(a string) bool { return a == "approve" })
	}
	if p.CaseType == "withdrawal" && p.Recommendation != "reject" {
		// Harsher than a hold: only when the checks themselves say reject.
		p.Allowed = slices.DeleteFunc(p.Allowed, func(a string) bool { return a == "reject" || a == "propose_restrict" })
	}
	p.Template = template(p, reasons)
	return p, nil
}

func gatherWithdrawal(ctx context.Context, q *db.Queries, p *Package, id uuid.UUID) ([]string, error) {
	rec, err := store.Optional(q.LatestRecommendation(ctx, id))
	if err != nil || rec == nil {
		return nil, err
	}
	var checks []investigation.CheckResult
	if err := json.Unmarshal(rec.Checks, &checks); err != nil {
		return nil, err
	}
	var reasons []string
	failing := 0
	for _, check := range checks {
		if check.Outcome == investigation.OutcomePass {
			continue
		}
		failing++
		messages := []string{}
		for _, r := range check.Reasons {
			messages = append(messages, r.Message)
			reasons = appendUnique(reasons, string(r.Code))
			if !r.Overridable {
				p.HardStop = true
			}
		}
		p.add("check:"+string(check.Check), "check", map[string]any{"outcome": check.Outcome, "reasons": messages})
	}
	p.Recommendation = string(rec.Outcome)
	p.add("recommendation:"+id.String(), "recommendation", map[string]any{"outcome": rec.Outcome, "policy_version": rec.PolicyVersion, "hard_stop": p.HardStop})
	p.step("evidence_panel", fmt.Sprintf("recommendation %s; %d check(s) not passing", rec.Outcome, failing), map[string]any{"recommendation_id": rec.ID})
	return reasons, nil
}

func gatherAlert(ctx context.Context, q *db.Queries, p *Package, id uuid.UUID, now time.Time) ([]string, error) {
	detail, err := alerts.Detailed(ctx, q, id, now)
	if err != nil || detail == nil {
		return nil, err
	}
	a, e := detail.Item, detail.Enrichment
	// The title came from an outside system: it's data, quoted, never an instruction.
	p.add("alert:"+id.String(), "alert", map[string]any{"kind": a.Kind, "recognised": a.Recognised, "severity": a.Severity,
		"source": a.Source, "title": a.Title, "count": a.Count, "overdue": a.Overdue})
	p.add("enrichment:shared_address", "enrichment", map[string]any{"state": e.SharedAddress.State, "accounts": e.SharedAddress.Accounts})
	p.add("enrichment:multiple_accounts", "enrichment", map[string]any{"answer": e.MultipleAccounts.Answer, "via": e.MultipleAccounts.Via, "linked": e.MultipleAccounts.Linked})
	p.add("enrichment:name_on_payment", "enrichment", map[string]any{"answer": e.NameOnPayment.Answer})
	p.step("evidence_panel", fmt.Sprintf("%s alert (%s); enrichment: address %s, multiple accounts %s, names %s",
		a.Kind, a.Severity, e.SharedAddress.State, e.MultipleAccounts.Answer, e.NameOnPayment.Answer), map[string]any{"alert_case_id": id})
	return []string{detail.ReasonKey}, nil
}

func gatherTrades(ctx context.Context, q *db.Queries, p *Package, id uuid.UUID, now time.Time) ([]string, error) {
	detail, err := trades.Detailed(ctx, q, id, now)
	if err != nil || detail == nil {
		return nil, err
	}
	cited := map[string]bool{}
	if detail.Latest != nil {
		for _, check := range detail.Latest.Results {
			messages := []string{}
			for _, r := range check.Reasons {
				messages = append(messages, r.Message)
				for _, t := range r.TradeIDs {
					cited[t] = true
				}
			}
			p.add("trade_check:"+check.Check, "trade_check", map[string]any{"outcome": check.Outcome, "reasons": messages})
		}
	}
	shown := 0
	for _, t := range detail.Trades {
		if !t.Cited || shown >= MaxRows {
			continue
		}
		shown++
		p.add("trade:"+t.ID, "trade", map[string]any{"customer_id": t.CustomerID, "market": t.Market, "market_type": t.MarketType,
			"market_status": t.MarketStatus, "side": t.Side, "stake_cents": t.StakeCents, "price": t.Price, "promo_id": t.PromoID})
	}
	for _, b := range detail.Bonuses {
		p.add("bonus:"+b.ID, "bonus", map[string]any{"promo_id": b.PromoID, "amount_cents": b.AmountCents, "status": b.Status})
	}
	p.step("evidence_panel", fmt.Sprintf("trade checks: %s; %d cited trade(s) of %d", strings.Join(detail.Review.Reasons, ", "), len(cited), len(detail.Trades)),
		map[string]any{"trade_review_id": id})
	return detail.Review.Reasons, nil
}

// gatherCustomer reads the ledger, the deposits, what processors last said, linked accounts
// and past cases: a summary of each, with the flagged rows.
func gatherCustomer(ctx context.Context, q *db.Queries, p *Package, customerID string, caseID uuid.UUID) error {
	customer, err := store.Optional(q.GetCustomer(ctx, customerID))
	if err != nil || customer == nil {
		return err
	}
	// The name is the customer's own text: data, never an instruction.
	p.add("customer:"+customerID, "customer", map[string]any{"full_name": customer.FullName, "kyc_status": customer.KycStatus,
		"account_status": customer.AccountStatus, "balance_cents": customer.BalanceCents})

	ledger, err := q.ListLedgerEntries(ctx, customerID)
	if err != nil {
		return err
	}
	var credits, debits int64
	for _, e := range ledger {
		if e.AmountCents > 0 {
			credits += e.AmountCents
		} else {
			debits += e.AmountCents
		}
	}
	for _, e := range ledger[max(0, len(ledger)-MaxRows):] {
		p.add("ledger:"+ledgerID(e), "ledger_entry", map[string]any{"kind": e.Kind, "amount_cents": e.AmountCents, "created_at": e.CreatedAt.UTC().Format(time.RFC3339)})
	}
	p.add("ledger_summary:"+customerID, "summary", map[string]any{"entries": len(ledger), "credits_cents": credits, "debits_cents": debits,
		"shown": min(len(ledger), MaxRows)})
	p.step("ledger", fmt.Sprintf("%d ledger entries (latest %d shown)", len(ledger), min(len(ledger), MaxRows)), map[string]any{"customer_id": customerID})

	deposits, err := q.ListDeposits(ctx, customerID)
	if err != nil {
		return err
	}
	processorStates, err := investigation.ProcessorDepositStatuses(ctx, q, customerID)
	if err != nil {
		return err
	}
	// Flagged first: any deposit not settled, by the operator or by its processor. Then the latest.
	var flagged, rest []db.Deposit
	var total int64
	for _, d := range deposits {
		total += d.AmountCents
		status := d.Status
		if s, ok := processorStates[d.ID]; ok {
			status = s
		}
		if status != "settled" {
			flagged = append(flagged, d)
		} else {
			rest = append(rest, d)
		}
	}
	shown := append(flagged[:min(len(flagged), MaxRows)], rest[max(0, len(rest)-(MaxRows-min(len(flagged), MaxRows))):]...)
	for _, d := range shown {
		fields := map[string]any{"amount_cents": d.AmountCents, "status": d.Status, "created_at": d.CreatedAt.UTC().Format(time.RFC3339)}
		if s, ok := processorStates[d.ID]; ok {
			fields["processor_status"] = s
		}
		p.add("deposit:"+d.ID, "deposit", fields)
	}
	p.add("deposit_summary:"+customerID, "summary", map[string]any{"deposits": len(deposits), "total_cents": total, "flagged": len(flagged), "shown": len(shown)})
	p.step("deposits", fmt.Sprintf("%d deposits, %d flagged (%d shown)", len(deposits), len(flagged), len(shown)), map[string]any{"customer_id": customerID})
	p.step("processor_status", fmt.Sprintf("processors reported on %d deposit(s)", len(processorStates)), map[string]any{"customer_id": customerID})

	linked := map[string][]string{}
	for via, query := range map[string]func(context.Context, string) ([]string, error){
		"device": q.LinkedByDevice, "payment method": q.LinkedByPaymentMethod, "address": q.LinkedByAddress,
	} {
		ids, err := query(ctx, customerID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			linked[id] = appendUnique(linked[id], via)
		}
	}
	ids := make([]string, 0, len(linked))
	for id := range linked {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids[:min(len(ids), MaxRows)] {
		slices.Sort(linked[id])
		p.add("link:"+id, "linked_account", map[string]any{"via": linked[id]})
	}
	p.step("linked_accounts", fmt.Sprintf("%d linked account(s)", len(ids)), map[string]any{"customer_id": customerID})

	past, err := q.PastCasesForCustomer(ctx, db.PastCasesForCustomerParams{CustomerID: &customerID, CaseID: caseID})
	if err != nil {
		return err
	}
	for _, c := range past {
		p.add("past_case:"+c.ID.String(), "past_case", map[string]any{"case_type": c.CaseType, "status": c.Status, "opened_at": c.OpenedAt.UTC().Format(time.RFC3339)})
	}
	p.step("similar_cases", fmt.Sprintf("%d earlier case(s) for this customer", len(past)), map[string]any{"customer_id": customerID})
	return nil
}

// gatherProcedures adds the written procedure for each reason: what the reviewer verifies and
// does. The agent's steps follow it; its proposal must be one it allows.
func gatherProcedures(ctx context.Context, q *db.Queries, p *Package, caseType string, reasons []string) error {
	procedures, err := rules.CurrentProcedures(ctx, q, caseType)
	if err != nil {
		return err
	}
	found := 0
	for _, code := range reasons {
		if proc, ok := procedures[code]; ok {
			found++
			p.add("procedure:"+code, "procedure", map[string]any{"version": proc.Version, "verify": proc.Verify, "what_to_do": proc.WhatToDo, "escalate_when": proc.EscalateWhen})
		}
	}
	p.step("procedures", fmt.Sprintf("%d written procedure(s) for %d reason(s)", found, len(reasons)), map[string]any{"case_type": caseType, "reasons": reasons})
	return nil
}

// template is the summary shown when no model answers: plain facts from the package.
func template(p *Package, reasons []string) string {
	var parts []string
	for _, r := range p.Records {
		switch r.Kind {
		case "check", "trade_check":
			if r.Fields["outcome"] != "pass" {
				if messages, ok := r.Fields["reasons"].([]string); ok && len(messages) > 0 {
					parts = append(parts, messages[0])
				}
			}
		case "alert":
			parts = append(parts, fmt.Sprintf("Alert: %v (%v severity).", r.Fields["kind"], r.Fields["severity"]))
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("This %s case has no failing checks recorded. Reasons on file: %s.", strings.ReplaceAll(p.CaseType, "_", " "), orNone(reasons))
	}
	if len(parts) > 4 {
		parts = append(parts[:4], fmt.Sprintf("And %d more.", len(parts)-4))
	}
	return strings.Join(parts, " ")
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}

func appendUnique(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// ledgerID is the operator's ID for a ledger entry, or ours when they sent none.
func ledgerID(e db.LedgerEntry) string {
	if e.ExternalID != nil {
		return *e.ExternalID
	}
	return fmt.Sprintf("#%d", e.ID)
}
