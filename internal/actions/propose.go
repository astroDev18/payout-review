package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Env is what proposing and approving need: the caller's transaction, clock, actor and role.
type Env struct {
	Q     *db.Queries
	Now   time.Time
	Actor lifecycle.Actor
	Role  domain.Role
	Mode  string // The adapter's mode: "api" or "manual".
}

// What a person can propose. reject_withdrawals is proposed by the system on a decline or
// chargeback (ProposeRejectPending), never through this.
var ProposableActions = []string{"restrict", "unrestrict", "add_flag", "add_note", "void_promo"}

// Flags, and the category each puts its action in. Responsible-gaming and SAR flags need a
// named approver in Compliance. Any other flag an operator uses is standard.
var flagCategories = map[string]string{
	"financial_integrity": "standard",
	"qr_never":            "standard",
	"bonus_abuse":         "standard",
	"responsible_gaming":  "responsible_gaming",
	"self_excluded":       "responsible_gaming",
	"cooling_off":         "responsible_gaming",
	"sar_filed":           "sar",
	"sar_watch":           "sar",
}

var KnownFlags = func() []string {
	flags := make([]string, 0, len(flagCategories))
	for f := range flagCategories {
		flags = append(flags, f)
	}
	slices.Sort(flags)
	return flags
}()

var flagPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)

// opposite: an open action of one kind refuses a proposal of the other for the same customer.
var opposite = map[string]string{"restrict": "unrestrict", "unrestrict": "restrict"}

// Proposal is a person's proposed action, from the case they're working.
type Proposal struct {
	FromCaseID uuid.UUID `json:"-"` // From the path: the case the action is proposed from.
	Action     string    `json:"action"`
	Flag       *string   `json:"flag"`
	Note       *string   `json:"note"`
	BonusID    *string   `json:"bonus_id"` // For void_promo: the customer's bonus to void.
	Reason     string    `json:"reason"`   // Why, in the proposer's words.
}

// Proposed is what a proposal did: a new action case, the same one already open, or a refusal
// because an opposite action is open. A refusal still links the two cases, and is audited.
type Proposed struct {
	Outcome       string     `json:"outcome"` // proposed, already_proposed, refused
	ActionID      *uuid.UUID `json:"action_id"`
	ConflictsWith *uuid.UUID `json:"conflicts_with"`
	Message       string     `json:"message"`
	Category      string     `json:"category,omitempty"`
}

func (p Proposal) problems() []domain.Problem {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if !slices.Contains(ProposableActions, p.Action) {
		add("action", "invalid_action", "One of restrict, unrestrict, add_flag, add_note or void_promo.")
	}
	if p.Action == "add_flag" && (p.Flag == nil || !flagPattern.MatchString(*p.Flag)) {
		add("flag", "invalid_flag", "A flag is lowercase letters, digits and underscores, e.g. financial_integrity.")
	}
	if p.Action != "add_flag" && p.Flag != nil {
		add("flag", "flag_not_allowed", "Only add_flag takes a flag.")
	}
	if p.Action == "add_note" && (p.Note == nil || strings.TrimSpace(*p.Note) == "" || len(*p.Note) > 2000) {
		add("note", "note_required", "The note to add, up to 2,000 characters.")
	}
	if p.Action != "add_note" && p.Note != nil {
		add("note", "note_not_allowed", "Only add_note takes a note; say why in reason.")
	}
	if p.Action == "void_promo" && (p.BonusID == nil || strings.TrimSpace(*p.BonusID) == "") {
		add("bonus_id", "bonus_required", "The bonus to void.")
	}
	if p.Action != "void_promo" && p.BonusID != nil {
		add("bonus_id", "bonus_not_allowed", "Only void_promo takes a bonus.")
	}
	if strings.TrimSpace(p.Reason) == "" || len(p.Reason) > 2000 {
		add("reason", "reason_required", "Say why, in up to 2,000 characters.")
	}
	return problems
}

// Propose records a proposed action as its own case, linked to the case it came from, with that
// case's evidence copied as it stands now.
func (e Env) Propose(ctx context.Context, p Proposal) (Proposed, error) {
	if e.Role != domain.RoleReviewer && e.Role != domain.RoleOpsAdmin && e.Role != domain.RoleFinanceCompliance {
		return Proposed{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_propose", Message: "Reviewers, ops and compliance propose account actions."})
	}
	if problems := p.problems(); len(problems) > 0 {
		return Proposed{}, domain.Invalid(problems...)
	}
	from, err := store.Optional(e.Q.GetCase(ctx, p.FromCaseID))
	if err != nil {
		return Proposed{}, err
	}
	if from == nil || from.CustomerID == nil {
		return Proposed{}, domain.Invalid(domain.Problem{Field: "from_case_id", Code: "no_customer_case",
			Message: "Propose from a case about a customer on file."})
	}
	if from.CaseType == "account_action" || from.CaseType == "write_back_failed" {
		return Proposed{}, domain.Invalid(domain.Problem{Field: "from_case_id", Code: "not_a_source_case",
			Message: "Propose from the case with the evidence, not from another action."})
	}
	customerID := *from.CustomerID
	if p.Action == "void_promo" {
		bonus, err := store.Optional(e.Q.CustomerBonus(ctx, db.CustomerBonusParams{CustomerID: customerID, ID: *p.BonusID}))
		if err != nil {
			return Proposed{}, err
		}
		if bonus == nil || bonus.PromoID == nil {
			return Proposed{}, domain.Invalid(domain.Problem{Field: "bonus_id", Code: "not_a_promo_bonus",
				Message: "Void one of this customer's bonuses granted under a promo."})
		}
	}
	// One customer's proposals one at a time, so two conflicting ones can't both get in.
	if err := e.Q.LockKey(ctx, "account-actions|"+customerID); err != nil {
		return Proposed{}, err
	}
	open, err := e.Q.OpenActionsForCustomer(ctx, customerID)
	if err != nil {
		return Proposed{}, err
	}
	for _, o := range open {
		existing := o.AccountAction
		if existing.Action == opposite[p.Action] {
			return e.refuse(ctx, from.ID, existing, p)
		}
		if existing.Action == p.Action && derefOr(existing.Flag, "") == derefOr(p.Flag, "") &&
			derefOr(existing.BonusID, "") == derefOr(p.BonusID, "") && p.Action != "add_note" {
			if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: existing.ID, LinkedCaseID: from.ID, Reason: "proposed_from"}); err != nil {
				return Proposed{}, err
			}
			id := existing.ID
			return Proposed{Outcome: "already_proposed", ActionID: &id, Category: existing.Category,
				Message: "The same action is already open for this customer; this case is linked to it."}, nil
		}
	}
	evidence, err := Evidence(ctx, e.Q, *from)
	if err != nil {
		return Proposed{}, err
	}
	category := Category(p.Action, p.Flag, evidence)
	note := p.Note
	if note != nil {
		trimmed := strings.TrimSpace(*note)
		note = &trimmed
	}
	id, err := e.insert(ctx, insertion{
		action: p.Action, flag: p.Flag, note: note, bonusID: p.BonusID, category: category, customerID: customerID,
		from: &from.ID, reason: strings.TrimSpace(p.Reason), evidence: evidence,
	})
	if err != nil {
		return Proposed{}, err
	}
	return Proposed{Outcome: "proposed", ActionID: &id, Category: category, Message: "Proposed: a person allowed to approve it will review it."}, nil
}

// refuse turns down a proposal that contradicts an open action, linking both cases so whoever
// reviews the open one sees the disagreement.
func (e Env) refuse(ctx context.Context, from uuid.UUID, existing db.AccountAction, p Proposal) (Proposed, error) {
	if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: existing.ID, LinkedCaseID: from, Reason: "conflicts_with"}); err != nil {
		return Proposed{}, err
	}
	err := lifecycle.Record(ctx, e.Q, existing.ID, e.Actor, domain.ActionActionRefused, map[string]any{
		"refused_action": p.Action, "from_case_id": from, "reason": p.Reason, "open_action": existing.Action,
	})
	if err != nil {
		return Proposed{}, err
	}
	id := existing.ID
	return Proposed{Outcome: "refused", ConflictsWith: &id,
		Message: fmt.Sprintf("A %s is already open for this customer. Resolve it first; the two cases are now linked.", existing.Action)}, nil
}

type insertion struct {
	action, category, customerID, reason string
	flag, note, bonusID                  *string
	from                                 *uuid.UUID
	evidence                             map[string]any
	withdrawals                          []uuid.UUID
}

func (e Env) insert(ctx context.Context, in insertion) (uuid.UUID, error) {
	raw, hash := hashed(in.evidence)
	id := uuid.New()
	err := e.Q.InsertCase(ctx, db.InsertCaseParams{
		ID: id, CaseType: "account_action", CustomerID: &in.customerID, Status: "proposed", CreatedBy: e.Actor.ID, OpenedAt: e.Now,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if in.withdrawals == nil {
		in.withdrawals = []uuid.UUID{}
	}
	_, err = e.Q.InsertAccountAction(ctx, db.InsertAccountActionParams{
		ID: id, Action: in.action, Flag: in.flag, Note: in.note, Category: in.category, CustomerID: in.customerID,
		ProposedFrom: in.from, ProposedBy: e.Actor.ID, ProposedAt: e.Now, Reason: in.reason,
		Evidence: raw, EvidenceHash: hash, WithdrawalIds: in.withdrawals, BonusID: in.bonusID,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if in.from != nil {
		if err := e.Q.InsertCaseLink(ctx, db.InsertCaseLinkParams{CaseID: id, LinkedCaseID: *in.from, Reason: "proposed_from"}); err != nil {
			return uuid.Nil, err
		}
	}
	err = lifecycle.Record(ctx, e.Q, id, e.Actor, domain.ActionActionProposed, map[string]any{
		"action": in.action, "flag": in.flag, "bonus_id": in.bonusID, "category": in.category, "from_case_id": in.from,
		"reason": in.reason, "evidence_hash": hash, "withdrawal_ids": in.withdrawals,
	})
	return id, err
}

// Category decides who may approve: a responsible-gaming or SAR flag, or an action proposed
// from a case Compliance flagged for SAR or about self-exclusion, needs Compliance by name.
func Category(action string, flag *string, evidence map[string]any) string {
	if action == "reject_withdrawals" {
		return "withdrawals"
	}
	if flag != nil {
		if c := flagCategories[*flag]; c != "" && c != "standard" {
			return c
		}
	}
	if sar, _ := evidence["sar_reasons"].([]string); len(sar) > 0 {
		return "sar"
	}
	if kind, _ := evidence["alert_kind"].(string); kind == "self_exclusion" {
		return "responsible_gaming"
	}
	return "standard"
}

// Evidence is the proposing case as it stands: copied, so later changes to that case never
// change what the approver was shown.
func Evidence(ctx context.Context, q *db.Queries, c db.Case) (map[string]any, error) {
	evidence := map[string]any{
		"case_id": c.ID, "case_type": c.CaseType, "status": c.Status, "customer_id": c.CustomerID,
		"opened_at": c.OpenedAt.UTC().Format(time.RFC3339),
	}
	switch c.CaseType {
	case "withdrawal":
		rec, err := store.Optional(q.LatestRecommendation(ctx, c.ID))
		if err != nil || rec == nil {
			return evidence, err
		}
		results, err := investigation.StoredResults(*rec)
		if err != nil {
			return nil, err
		}
		var reasons []map[string]any
		for _, check := range results {
			for _, r := range check.Reasons {
				reasons = append(reasons, map[string]any{"check": check.Check, "code": r.Code, "message": r.Message, "overridable": r.Overridable})
			}
		}
		evidence["recommendation"] = rec.Outcome
		evidence["recommendation_id"] = rec.ID
		evidence["reasons"] = reasons
		evidence["sar_reasons"] = append([]string{}, rec.SarReasons...)
	case "alert":
		a, err := q.GetAlertCase(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		evidence["alert_kind"] = a.AlertCase.Kind
		evidence["alert_title"] = a.AlertCase.Title
		evidence["alert_source"] = a.AlertCase.Source
		evidence["severity"] = a.AlertCase.Severity
	case "trade_review":
		run, err := store.Optional(q.LatestTradeCheckRun(ctx, c.ID))
		if err != nil {
			return nil, err
		}
		review, err := q.GetTradeReview(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		evidence["trade_group_id"] = review.TradeReview.GroupID
		if run != nil {
			// The failing checks as recorded: each reason with the trades it names.
			var results []struct {
				Check   string `json:"check"`
				Outcome string `json:"outcome"`
				Reasons []struct {
					Code     string   `json:"code"`
					Message  string   `json:"message"`
					TradeIDs []string `json:"trade_ids"`
				} `json:"reasons"`
			}
			if err := json.Unmarshal(run.Results, &results); err != nil {
				return nil, err
			}
			reasons := []map[string]any{}
			for _, r := range results {
				for _, reason := range r.Reasons {
					reasons = append(reasons, map[string]any{"check": r.Check, "code": reason.Code, "message": reason.Message, "trade_ids": reason.TradeIDs})
				}
			}
			evidence["trade_reasons"] = reasons
			evidence["trade_check_run"] = run.ID
		}
	case "document_request":
		r, err := q.GetDocumentRequest(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		items, err := q.ListDocumentItems(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		documents := make([]map[string]any, 0, len(items))
		for _, item := range items {
			// References and outcomes only: the documents stay with the vendor.
			documents = append(documents, map[string]any{
				"kind": item.Kind, "state": item.State, "document_ref": item.VendorDocumentRef,
				"vendor_result": item.VendorResult, "decided_by": item.DecidedBy, "reject_reason": item.RejectReason,
			})
		}
		evidence["documents"] = documents
		evidence["document_reason_code"] = r.ReasonCode
	default:
		p, err := store.Optional(q.GetProcessorCase(ctx, c.ID))
		if err != nil {
			return nil, err
		}
		if p != nil {
			evidence["processor"] = p.Adapter
			evidence["processor_kind"] = p.Kind
			evidence["item_ref"] = p.ItemRef
			evidence["deposit_id"] = p.DepositID
			evidence["amount_cents"] = p.AmountCents
			evidence["processor_reason_code"] = p.ProcessorReasonCode
		}
	}
	return evidence, nil
}

// hashed is the evidence as stored and its SHA-256: encoding/json sorts map keys, so the same
// evidence always hashes the same.
func hashed(evidence map[string]any) (json.RawMessage, string) {
	raw, _ := json.Marshal(evidence)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func derefOr(s *string, fallback string) string {
	if s == nil {
		return fallback
	}
	return *s
}
