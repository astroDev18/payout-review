package views

import (
	"context"
	"fmt"
	"slices"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/store"
)

// recentLimit is how many deposits and withdrawals the reviewer sees at a glance.
const recentLimit = 5

// CustomerContext is the account at a glance, so a reviewer needn't open five other systems.
type CustomerContext struct {
	FullName          string           `json:"full_name"`
	KycStatus         string           `json:"kyc_status"`
	AccountStatus     string           `json:"account_status"`
	BalanceCents      int64            `json:"balance_cents"`
	CustomerSince     time.Time        `json:"customer_since"`
	RecentDeposits    []DepositLine    `json:"recent_deposits"`
	RecentWithdrawals []WithdrawalLine `json:"recent_withdrawals"`
}

type DepositLine struct {
	ID              string    `json:"id"`
	AmountCents     int64     `json:"amount_cents"`
	Status          string    `json:"status"`
	PaymentMethodID string    `json:"payment_method_id"`
	CreatedAt       time.Time `json:"created_at"`
}

// WithdrawalLine is an earlier withdrawal: from payout history, or one of ours.
type WithdrawalLine struct {
	Reference   string    `json:"reference"`
	AmountCents int64     `json:"amount_cents"`
	Status      string    `json:"status"`
	RequestedAt time.Time `json:"requested_at"`
}

func buildCustomerContext(ctx context.Context, q *db.Queries, w db.WithdrawalCase) (CustomerContext, error) {
	customer, err := q.GetCustomer(ctx, w.CustomerID)
	if err != nil {
		return CustomerContext{}, fmt.Errorf("load customer: %w", err)
	}
	deposits, err := q.ListDeposits(ctx, w.CustomerID)
	if err != nil {
		return CustomerContext{}, fmt.Errorf("load deposits: %w", err)
	}
	// What reviewers see matches what the checks read: the processor's word wins.
	processorStates, err := investigation.ProcessorDepositStatuses(ctx, q, w.CustomerID)
	if err != nil {
		return CustomerContext{}, err
	}
	for i, d := range deposits {
		if status, ok := processorStates[d.ID]; ok {
			deposits[i].Status = status
		}
	}
	history, err := q.ListPayoutHistory(ctx, w.CustomerID)
	if err != nil {
		return CustomerContext{}, fmt.Errorf("load payout history: %w", err)
	}
	ours, err := q.ListPastWithdrawals(ctx, db.ListPastWithdrawalsParams{
		CustomerID: w.CustomerID, ExternalReference: w.ExternalReference,
	})
	if err != nil {
		return CustomerContext{}, fmt.Errorf("load past withdrawals: %w", err)
	}

	view := CustomerContext{
		FullName:          customer.FullName,
		KycStatus:         customer.KycStatus,
		AccountStatus:     customer.AccountStatus,
		BalanceCents:      customer.BalanceCents,
		CustomerSince:     customer.CreatedAt,
		RecentDeposits:    []DepositLine{},
		RecentWithdrawals: []WithdrawalLine{},
	}
	for _, d := range deposits {
		view.RecentDeposits = append(view.RecentDeposits, DepositLine{
			ID: d.ID, AmountCents: d.AmountCents, Status: d.Status, PaymentMethodID: d.PaymentMethodID, CreatedAt: d.CreatedAt,
		})
	}
	for _, p := range history {
		view.RecentWithdrawals = append(view.RecentWithdrawals, WithdrawalLine{
			Reference: p.ID, AmountCents: p.AmountCents, Status: string(domain.StatusPaid), RequestedAt: p.RequestedAt,
		})
	}
	for _, o := range ours {
		view.RecentWithdrawals = append(view.RecentWithdrawals, WithdrawalLine{
			Reference: o.ExternalReference, AmountCents: o.AmountCents, Status: string(o.Status), RequestedAt: o.RequestedAt,
		})
	}
	view.RecentDeposits = newestFirst(view.RecentDeposits, func(d DepositLine) time.Time { return d.CreatedAt })
	view.RecentWithdrawals = newestFirst(view.RecentWithdrawals, func(l WithdrawalLine) time.Time { return l.RequestedAt })
	return view, nil
}

// newestFirst sorts by time, newest first, and keeps the most recent few.
func newestFirst[T any](items []T, at func(T) time.Time) []T {
	slices.SortFunc(items, func(a, b T) int { return at(b).Compare(at(a)) })
	return items[:min(len(items), recentLimit)]
}

// CustomerProfile lets a reviewer open a linked customer and compare them with this one.
type CustomerProfile struct {
	ID          string          `json:"id"`
	Context     CustomerContext `json:"context"`
	Withdrawals []Summary       `json:"withdrawals"`
}

func LoadCustomerProfile(ctx context.Context, q *db.Queries, customerID string) (CustomerProfile, error) {
	customer, err := store.Optional(q.GetCustomer(ctx, customerID))
	if err != nil {
		return CustomerProfile{}, err
	}
	if customer == nil {
		return CustomerProfile{}, domain.NotFound(domain.Problem{
			Field: "id", Code: "customer_not_found", Message: "No customer " + customerID + ".",
		})
	}
	account, err := buildCustomerContext(ctx, q, db.WithdrawalCase{CustomerID: customerID})
	if err != nil {
		return CustomerProfile{}, err
	}
	rows, err := q.ListCustomerSummaries(ctx, customerID)
	if err != nil {
		return CustomerProfile{}, err
	}
	profile := CustomerProfile{ID: customerID, Context: account, Withdrawals: []Summary{}}
	for _, row := range rows {
		profile.Withdrawals = append(profile.Withdrawals, SummaryOf(row.WithdrawalCase, row.Recommendation, row.SarReasons))
	}
	return profile, nil
}
