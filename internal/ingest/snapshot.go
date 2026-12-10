// Package ingest takes the operator's upstream data in: one customer's account, payment methods,
// deposits, bets, bonuses, alerts, past payouts and wallet ledger, as one snapshot.
package ingest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"payoutreview/internal/domain"
	"payoutreview/internal/trades"
)

// Snapshot is a customer as the operator's systems see them now. Resending it is harmless:
// rows are matched by the operator's own IDs, updated in place, and never deleted.
type Snapshot struct {
	FullName      string    `json:"full_name"`
	KYCStatus     string    `json:"kyc_status"`
	AccountStatus string    `json:"account_status"`
	BalanceCents  int64     `json:"balance_cents"` // The wallet's stored balance.
	CreatedAt     time.Time `json:"created_at"`
	// When each status took its current value, if the operator knows. Without one, a status
	// counts from the row's creation the first time it's sent, and from the moment ingest sees
	// it change after that. Backtests judge past withdrawals by these times.
	KYCStatusSince     *time.Time `json:"kyc_status_since,omitempty"`
	AccountStatusSince *time.Time `json:"account_status_since,omitempty"`
	// The customer's user ID at the identity service, so they can track their own withdrawals.
	LoginID *string `json:"login_id,omitempty"`
	// The physical address, if the operator holds one. Optional; resending without it keeps it.
	Address        *Address        `json:"address,omitempty"`
	PaymentMethods []PaymentMethod `json:"payment_methods"`
	DeviceIDs      []string        `json:"device_ids"`
	Deposits       []Deposit       `json:"deposits"`
	Bets           []Bet           `json:"bets"`
	Bonuses        []Bonus         `json:"bonuses"`
	RiskAlerts     []RiskAlert     `json:"risk_alerts"`
	PayoutHistory  []Payout        `json:"payout_history"`
	LedgerEntries  []LedgerEntry   `json:"ledger_entries"`
	// Trades on the operator's trading markets. Each trade's customer_id is this customer (it may
	// be left out). Large volumes go to POST /ingest/trades instead: the snapshot has a 1 MB limit.
	Trades []trades.Trade `json:"trades"`
}

type PaymentMethod struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"`
	HolderName        string    `json:"holder_name"`
	HolderType        string    `json:"holder_type"`
	Fingerprint       string    `json:"fingerprint"` // Same physical card or account, same value.
	OwnershipVerified bool      `json:"ownership_verified"`
	CreatedAt         time.Time `json:"created_at"`
}

type Deposit struct {
	ID              string     `json:"id"`
	PaymentMethodID string     `json:"payment_method_id"`
	AmountCents     int64      `json:"amount_cents"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	StatusSince     *time.Time `json:"status_since,omitempty"`
	// How the processor knows this deposit, so its chargebacks and returns match exactly.
	// Optional, sent together; once sent they're kept.
	Processor              *string `json:"processor,omitempty"`
	ProcessorTransactionID *string `json:"processor_transaction_id,omitempty"`
}

type Bet struct {
	ID          string     `json:"id"`
	StakeCents  int64      `json:"stake_cents"`
	Status      string     `json:"status"`
	PlacedAt    time.Time  `json:"placed_at"`
	StatusSince *time.Time `json:"status_since,omitempty"`
}

type Bonus struct {
	ID                    string     `json:"id"`
	AmountCents           int64      `json:"amount_cents"`
	WageringRequiredCents int64      `json:"wagering_required_cents"`
	WageredCents          int64      `json:"wagered_cents"`
	Status                string     `json:"status"`
	GrantedAt             time.Time  `json:"granted_at"`
	StatusSince           *time.Time `json:"status_since,omitempty"`
	// The promo it was granted under, if any: its terms set the turnover the trades must meet.
	PromoID *string `json:"promo_id,omitempty"`
}

type RiskAlert struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	StatusSince *time.Time `json:"status_since,omitempty"`
}

// Payout is one paid before this service existed, from the payments system.
type Payout struct {
	ID              string    `json:"id"`
	PaymentMethodID string    `json:"payment_method_id"`
	AmountCents     int64     `json:"amount_cents"`
	RequestedAt     time.Time `json:"requested_at"`
	PaidAt          time.Time `json:"paid_at"`
}

// LedgerEntry is one signed movement in the wallet. It never changes once sent.
type LedgerEntry struct {
	ID                  string    `json:"id"`
	Kind                string    `json:"kind"`
	AmountCents         int64     `json:"amount_cents"`
	DepositID           *string   `json:"deposit_id,omitempty"`
	BetID               *string   `json:"bet_id,omitempty"`
	BonusID             *string   `json:"bonus_id,omitempty"`
	WithdrawalReference *string   `json:"withdrawal_reference,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// Counts is how many rows of each kind a snapshot carried, as recorded and returned.
type Counts struct {
	PaymentMethods int `json:"payment_methods"`
	Devices        int `json:"devices"`
	Deposits       int `json:"deposits"`
	Bets           int `json:"bets"`
	Bonuses        int `json:"bonuses"`
	RiskAlerts     int `json:"risk_alerts"`
	PayoutHistory  int `json:"payout_history"`
	LedgerEntries  int `json:"ledger_entries"`
	Trades         int `json:"trades"`
}

func (s Snapshot) Counts() Counts {
	return Counts{
		PaymentMethods: len(s.PaymentMethods), Devices: len(s.DeviceIDs), Deposits: len(s.Deposits),
		Bets: len(s.Bets), Bonuses: len(s.Bonuses), RiskAlerts: len(s.RiskAlerts),
		PayoutHistory: len(s.PayoutHistory), LedgerEntries: len(s.LedgerEntries), Trades: len(s.Trades),
	}
}

// Problems lists every structural error at once. Status and kind values are not judged here:
// an unfamiliar one is stored as sent, so the checks see it and block approval.
func (s Snapshot) Problems(customerID string) []domain.Problem {
	p := problems{}
	p.identifier("customer_id", customerID)
	p.text("full_name", s.FullName, 1000)
	p.text("kyc_status", s.KYCStatus, 32)
	p.text("account_status", s.AccountStatus, 32)
	p.timestamp("created_at", s.CreatedAt)
	p.since("kyc_status_since", s.KYCStatusSince, s.CreatedAt)
	p.since("account_status_since", s.AccountStatusSince, s.CreatedAt)
	if s.LoginID != nil {
		p.identifier("login_id", *s.LoginID)
	}
	if s.Address != nil {
		s.Address.problems(&p)
	}

	p.uniqueIDs("payment_methods", len(s.PaymentMethods), func(i int) string { return s.PaymentMethods[i].ID })
	for i, m := range s.PaymentMethods {
		at := fmt.Sprintf("payment_methods[%d].", i)
		p.text(at+"kind", m.Kind, 32)
		p.text(at+"holder_name", m.HolderName, 1000)
		p.text(at+"holder_type", m.HolderType, 32)
		p.identifier(at+"fingerprint", m.Fingerprint)
		p.timestamp(at+"created_at", m.CreatedAt)
	}
	for i, device := range s.DeviceIDs {
		p.identifier(fmt.Sprintf("device_ids[%d]", i), device)
	}
	deposits := p.uniqueIDs("deposits", len(s.Deposits), func(i int) string { return s.Deposits[i].ID })
	for i, d := range s.Deposits {
		at := fmt.Sprintf("deposits[%d].", i)
		p.identifier(at+"payment_method_id", d.PaymentMethodID)
		p.positive(at+"amount_cents", d.AmountCents)
		p.text(at+"status", d.Status, 32)
		p.timestamp(at+"created_at", d.CreatedAt)
		p.since(at+"status_since", d.StatusSince, d.CreatedAt)
		if (d.Processor == nil) != (d.ProcessorTransactionID == nil) {
			p.add(at+"processor_transaction_id", "processor_fields_together",
				"Send processor and processor_transaction_id together, or neither.")
		}
		if d.Processor != nil && !slices.Contains(domain.Processors, *d.Processor) {
			p.add(at+"processor", "unknown_processor", "One of: "+strings.Join(domain.Processors, ", ")+".")
		}
		if d.ProcessorTransactionID != nil {
			p.identifier(at+"processor_transaction_id", *d.ProcessorTransactionID)
		}
	}
	bets := p.uniqueIDs("bets", len(s.Bets), func(i int) string { return s.Bets[i].ID })
	for i, b := range s.Bets {
		at := fmt.Sprintf("bets[%d].", i)
		p.positive(at+"stake_cents", b.StakeCents)
		p.text(at+"status", b.Status, 32)
		p.timestamp(at+"placed_at", b.PlacedAt)
		p.since(at+"status_since", b.StatusSince, b.PlacedAt)
	}
	bonuses := p.uniqueIDs("bonuses", len(s.Bonuses), func(i int) string { return s.Bonuses[i].ID })
	for i, b := range s.Bonuses {
		at := fmt.Sprintf("bonuses[%d].", i)
		p.positive(at+"amount_cents", b.AmountCents)
		p.notNegative(at+"wagering_required_cents", b.WageringRequiredCents)
		p.notNegative(at+"wagered_cents", b.WageredCents)
		p.text(at+"status", b.Status, 32)
		p.timestamp(at+"granted_at", b.GrantedAt)
		p.since(at+"status_since", b.StatusSince, b.GrantedAt)
		if b.PromoID != nil {
			p.identifier(at+"promo_id", *b.PromoID)
		}
	}
	for i, t := range s.Trades {
		if t.CustomerID != "" && t.CustomerID != customerID {
			p.add(fmt.Sprintf("trades[%d].customer_id", i), "other_customer", "A snapshot's trades are this customer's; leave customer_id out.")
		}
	}
	p.list = append(p.list, trades.Problems(s.CustomerTrades(customerID), "trades")...)
	p.uniqueIDs("risk_alerts", len(s.RiskAlerts), func(i int) string { return s.RiskAlerts[i].ID })
	for i, a := range s.RiskAlerts {
		at := fmt.Sprintf("risk_alerts[%d].", i)
		p.text(at+"kind", a.Kind, 64)
		p.text(at+"status", a.Status, 32)
		p.timestamp(at+"created_at", a.CreatedAt)
		p.since(at+"status_since", a.StatusSince, a.CreatedAt)
	}
	p.uniqueIDs("payout_history", len(s.PayoutHistory), func(i int) string { return s.PayoutHistory[i].ID })
	for i, h := range s.PayoutHistory {
		at := fmt.Sprintf("payout_history[%d].", i)
		p.identifier(at+"payment_method_id", h.PaymentMethodID)
		p.positive(at+"amount_cents", h.AmountCents)
		p.timestamp(at+"requested_at", h.RequestedAt)
		p.timestamp(at+"paid_at", h.PaidAt)
	}
	p.uniqueIDs("ledger_entries", len(s.LedgerEntries), func(i int) string { return s.LedgerEntries[i].ID })
	for i, e := range s.LedgerEntries {
		at := fmt.Sprintf("ledger_entries[%d].", i)
		p.text(at+"kind", e.Kind, 32)
		if e.AmountCents == 0 {
			p.add(at+"amount_cents", "invalid_amount", "A ledger entry moves money: not zero.")
		}
		// A link must point at a row in this same snapshot, so it can't name another customer's.
		p.link(at+"deposit_id", e.DepositID, deposits)
		p.link(at+"bet_id", e.BetID, bets)
		p.link(at+"bonus_id", e.BonusID, bonuses)
		if e.WithdrawalReference != nil {
			p.identifier(at+"withdrawal_reference", *e.WithdrawalReference)
		}
		p.timestamp(at+"created_at", e.CreatedAt)
	}
	return p.list
}

// problems collects format errors, each naming the exact field to fix.
type problems struct{ list []domain.Problem }

func (p *problems) add(field, code, message string) {
	p.list = append(p.list, domain.Problem{Field: field, Code: code, Message: message})
}

func (p *problems) identifier(field, value string) {
	if value == "" || len(value) > 64 {
		p.add(field, "invalid_identifier", "Required, at most 64 characters.")
	}
}

func (p *problems) text(field, value string, maxLength int) {
	if value == "" || len(value) > maxLength {
		p.add(field, "invalid_text", fmt.Sprintf("Required, at most %d characters.", maxLength))
	}
}

func (p *problems) timestamp(field string, value time.Time) {
	if value.IsZero() {
		p.add(field, "invalid_timestamp", "Required: an RFC 3339 timestamp.")
	}
}

// since is optional, and a status can't date from before its row existed.
func (p *problems) since(field string, value *time.Time, created time.Time) {
	if value != nil && (value.IsZero() || value.Before(created)) {
		p.add(field, "invalid_timestamp", "An RFC 3339 timestamp, no earlier than the row's own creation time.")
	}
}

func (p *problems) positive(field string, cents int64) {
	if cents <= 0 {
		p.add(field, "invalid_amount", "Whole cents, greater than zero.")
	}
}

func (p *problems) notNegative(field string, cents int64) {
	if cents < 0 {
		p.add(field, "invalid_amount", "Whole cents, zero or more.")
	}
}

// uniqueIDs checks each row's ID, refuses repeats within the list, and returns the set.
func (p *problems) uniqueIDs(list string, n int, id func(int) string) map[string]bool {
	seen := make(map[string]bool, n)
	for i := range n {
		field := fmt.Sprintf("%s[%d].id", list, i)
		p.identifier(field, id(i))
		if seen[id(i)] {
			p.add(field, "duplicate_id", "Each ID appears once per snapshot.")
		}
		seen[id(i)] = true
	}
	return seen
}

func (p *problems) link(field string, value *string, allowed map[string]bool) {
	if value != nil && !allowed[*value] {
		p.add(field, "unknown_reference", "Must name a row sent in this same snapshot.")
	}
}

// CustomerTrades is the snapshot's trades with this customer's ID on each, as they're stored.
func (s Snapshot) CustomerTrades(customerID string) []trades.Trade {
	out := make([]trades.Trade, len(s.Trades))
	for i, t := range s.Trades {
		t.CustomerID = customerID
		out[i] = t
	}
	return out
}
