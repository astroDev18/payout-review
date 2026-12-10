package investigation

import (
	"context"
	"fmt"
	"slices"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// Candidate is the withdrawal under investigation, stored or only being scored in shadow mode.
type Candidate struct {
	CustomerID        string
	PayoutMethodID    string
	AmountCents       int64
	ExternalReference string
	RequestedAt       time.Time
}

func CandidateOf(w db.WithdrawalCase) Candidate {
	return Candidate{
		CustomerID:        w.CustomerID,
		PayoutMethodID:    w.PayoutMethodID,
		AmountCents:       w.AmountCents,
		ExternalReference: w.ExternalReference,
		RequestedAt:       w.RequestedAt,
	}
}

// PastRequest is another withdrawal by the same customer: from payout history, or one of ours.
type PastRequest struct {
	AmountCents int64
	RequestedAt time.Time
	PaidAt      *time.Time
}

// Link is another customer sharing a card, bank account or device with this one.
type Link struct {
	CustomerID string
	Via        string
	Value      string
}

// CustomerContext is everything the checks may look at, loaded once, so each check is a pure
// function of it and can be tested without a database.
type CustomerContext struct {
	Customer     db.Customer
	PayoutMethod db.PaymentMethod
	Deposits     []db.Deposit
	Bets         []db.Bet
	Ledger       []db.LedgerEntry
	Bonuses      []db.Bonus
	Alerts       []db.RiskAlert
	// Open alert cases in this service's own triage queue (step 6), not the snapshot's alerts.
	AlertCases   []AlertCase
	Links        []Link
	PastRequests []PastRequest
	// What payment processors report: open chargeback and decline cases, and facts carrying a
	// status word nobody has mapped yet. Deposits above already carry the processor's state.
	ProcessorCases  []ProcessorCase
	UnknownStatuses []UnknownStatus
	// Trade reviews (step 9) still open on the customer: each holds their withdrawals.
	TradeReviews []TradeReviewCase
}

// TradeReviewCase is an open trade review on the customer.
type TradeReviewCase struct {
	CaseID      string     `json:"case_id"`
	Status      string     `json:"status"`
	EscalatedTo *string    `json:"escalated_to"`
	OpenedAt    time.Time  `json:"opened_at"`
	SLADueAt    *time.Time `json:"sla_due_at"`
}

// AlertCase is an alert case still open on the customer: someone has yet to triage it.
type AlertCase struct {
	CaseID     string    `json:"case_id"`
	Kind       string    `json:"kind"`
	Recognised bool      `json:"recognised"`
	Severity   string    `json:"severity"`
	OpenedAt   time.Time `json:"opened_at"`
}

// ProcessorCase is an open chargeback or decline on one of the customer's deposits.
type ProcessorCase struct {
	CaseID      string `json:"case_id"`
	Kind        string `json:"kind"`
	Adapter     string `json:"adapter"`
	DepositID   string `json:"deposit_id"`
	AmountCents int64  `json:"amount_cents"`
	Partial     bool   `json:"partial"`
}

// UnknownStatus is a processor fact whose word isn't mapped, and the one grouped case for it.
type UnknownStatus struct {
	CaseID    string `json:"case_id"`
	Adapter   string `json:"adapter"`
	Word      string `json:"status"`
	DepositID string `json:"deposit_id"`
}

// processorDepositStatus is how a processor's state reads in the operator's own deposit words.
var processorDepositStatus = map[string]string{
	"deposit_pending": "pending", "deposit_settled": "settled", "chargeback_reversed": "settled",
	"deposit_declined": "reversed", "deposit_returned": "reversed", "deposit_charged_back": "charged_back",
}

func (c CustomerContext) lastPaidBefore(moment time.Time) *time.Time {
	var last *time.Time
	for _, request := range c.PastRequests {
		paid := request.PaidAt
		if paid != nil && !paid.After(moment) && (last == nil || paid.After(*last)) {
			last = paid
		}
	}
	return last
}

func LoadContext(ctx context.Context, q *db.Queries, candidate Candidate) (CustomerContext, error) {
	var c CustomerContext
	var err error
	if c.Customer, err = q.GetCustomer(ctx, candidate.CustomerID); err != nil {
		return c, fmt.Errorf("load customer %s: %w", candidate.CustomerID, err)
	}
	if c.PayoutMethod, err = q.GetPaymentMethod(ctx, candidate.PayoutMethodID); err != nil {
		return c, fmt.Errorf("load payout method %s: %w", candidate.PayoutMethodID, err)
	}
	id := candidate.CustomerID
	if c.Deposits, err = q.ListDeposits(ctx, id); err != nil {
		return c, fmt.Errorf("load deposits: %w", err)
	}
	if c.Bets, err = q.ListBets(ctx, id); err != nil {
		return c, fmt.Errorf("load bets: %w", err)
	}
	if c.Ledger, err = q.ListLedgerEntries(ctx, id); err != nil {
		return c, fmt.Errorf("load ledger: %w", err)
	}
	if c.Bonuses, err = q.ListBonuses(ctx, id); err != nil {
		return c, fmt.Errorf("load bonuses: %w", err)
	}
	if c.Alerts, err = q.ListRiskAlerts(ctx, id); err != nil {
		return c, fmt.Errorf("load risk alerts: %w", err)
	}
	open, err := q.OpenAlertCasesForCustomer(ctx, &id)
	if err != nil {
		return c, fmt.Errorf("load alert cases: %w", err)
	}
	for _, a := range open {
		c.AlertCases = append(c.AlertCases, AlertCase{CaseID: a.ID.String(), Kind: a.Kind, Recognised: a.Recognised,
			Severity: a.Severity, OpenedAt: a.OpenedAt})
	}
	if c.Links, err = loadLinks(ctx, q, id, c.PayoutMethod.Fingerprint); err != nil {
		return c, err
	}
	if c.PastRequests, err = loadPastRequests(ctx, q, candidate); err != nil {
		return c, err
	}
	if err = loadProcessorFacts(ctx, q, &c); err != nil {
		return c, err
	}
	reviews, err := q.OpenTradeReviewsForCustomer(ctx, id)
	if err != nil {
		return c, fmt.Errorf("load trade reviews: %w", err)
	}
	for _, r := range reviews {
		tr := TradeReviewCase{CaseID: r.ID.String(), Status: r.Status, EscalatedTo: r.EscalatedTo, OpenedAt: r.OpenedAt}
		if r.SlaDueAt.Valid {
			tr.SLADueAt = &r.SlaDueAt.Time
		}
		c.TradeReviews = append(c.TradeReviews, tr)
	}
	return c, nil
}

// ProcessorDepositStatuses is each deposit's status as its processor last reported it, in the
// operator's words; deposits the processor hasn't reported on are absent.
func ProcessorDepositStatuses(ctx context.Context, q *db.Queries, customerID string) (map[string]string, error) {
	overlay, err := q.ProcessorDepositOverlay(ctx, &customerID)
	if err != nil {
		return nil, fmt.Errorf("load processor deposit states: %w", err)
	}
	states := map[string]string{}
	for _, row := range overlay {
		if row.DepositID != nil && row.Meaning != nil {
			if status, ok := processorDepositStatus[*row.Meaning]; ok {
				states[*row.DepositID] = status
			}
		}
	}
	return states, nil
}

// loadProcessorFacts lays the processor's view over the operator's: its latest applied state of
// each deposit wins, and its open cases and unmapped words come along for the processor check.
func loadProcessorFacts(ctx context.Context, q *db.Queries, c *CustomerContext) error {
	id := c.Customer.ID
	states, err := ProcessorDepositStatuses(ctx, q, id)
	if err != nil {
		return err
	}
	for i, deposit := range c.Deposits {
		if status, ok := states[deposit.ID]; ok {
			c.Deposits[i].Status = status
		}
	}
	disputes, err := q.OpenDisputeCasesForCustomer(ctx, &id)
	if err != nil {
		return fmt.Errorf("load processor cases: %w", err)
	}
	for _, row := range disputes {
		p := row.ProcessorCase
		pc := ProcessorCase{CaseID: p.ID.String(), Kind: p.Kind, Adapter: p.Adapter}
		if p.DepositID != nil {
			pc.DepositID = *p.DepositID
		}
		if p.AmountCents != nil {
			pc.AmountCents = *p.AmountCents
		}
		pc.Partial = p.AmountCents != nil && p.DepositAmountCents != nil && *p.AmountCents < *p.DepositAmountCents
		c.ProcessorCases = append(c.ProcessorCases, pc)
	}
	unknown, err := q.OpenUnknownStatusFactsForCustomer(ctx, &id)
	if err != nil {
		return fmt.Errorf("load unknown processor statuses: %w", err)
	}
	for _, row := range unknown {
		u := UnknownStatus{CaseID: row.CaseID.String(), Adapter: row.Adapter, Word: row.RawStatus}
		if row.DepositID != nil {
			u.DepositID = *row.DepositID
		}
		c.UnknownStatuses = append(c.UnknownStatuses, u)
	}
	return nil
}

func loadLinks(ctx context.Context, q *db.Queries, customerID, payoutFingerprint string) ([]Link, error) {
	methods, err := q.SharedPaymentMethods(ctx, db.SharedPaymentMethodsParams{
		CustomerID: customerID, PayoutFingerprint: payoutFingerprint,
	})
	if err != nil {
		return nil, fmt.Errorf("load shared payment methods: %w", err)
	}
	devices, err := q.SharedDevices(ctx, customerID)
	if err != nil {
		return nil, fmt.Errorf("load shared devices: %w", err)
	}
	var links []Link
	for _, method := range methods {
		links = append(
			links,
			Link{CustomerID: method.CustomerID, Via: "payment method", Value: method.Fingerprint},
		)
	}
	for _, device := range devices {
		links = append(links, Link{CustomerID: device.CustomerID, Via: "device", Value: device.DeviceID})
	}
	return links, nil
}

func loadPastRequests(ctx context.Context, q *db.Queries, candidate Candidate) ([]PastRequest, error) {
	history, err := q.ListPayoutHistory(ctx, candidate.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("load payout history: %w", err)
	}
	ours, err := q.ListPastWithdrawals(ctx, db.ListPastWithdrawalsParams{
		CustomerID: candidate.CustomerID, ExternalReference: candidate.ExternalReference,
	})
	if err != nil {
		return nil, fmt.Errorf("load past withdrawals: %w", err)
	}
	var requests []PastRequest
	for _, payout := range history {
		requests = append(requests, PastRequest{payout.AmountCents, payout.RequestedAt, &payout.PaidAt})
	}
	for _, w := range ours {
		var paidAt *time.Time
		if w.Status == domain.StatusPaid {
			paidAt = &w.StatusChangedAt
		}
		requests = append(requests, PastRequest{w.AmountCents, w.RequestedAt, paidAt})
	}
	slices.SortFunc(requests, func(a, b PastRequest) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return requests, nil
}
