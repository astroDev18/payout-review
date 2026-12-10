package backtest

import (
	"context"
	"fmt"
	"slices"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
)

// batchSize is how many customers each read covers.
const batchSize = 500

// customerData is everything on file for one customer today, before any as-of view is taken.
type customerData struct {
	customer      db.Customer
	deposits      []db.Deposit
	bets          []db.Bet
	ledger        []db.LedgerEntry
	bonuses       []db.Bonus
	alerts        []db.RiskAlert
	payouts       []db.PayoutHistory
	ours          []db.PastWithdrawalsInRow
	sharedMethods []db.SharedPaymentMethodsInRow
	sharedDevices []db.SharedDevicesInRow
	// history[subject][subject ID] is every status that row has held, oldest first.
	history map[string]map[string][]db.StatusHistory
}

// loadCustomers reads every listed customer's data, a batch at a time. A customer with no
// record is simply absent from the result.
func loadCustomers(ctx context.Context, q *db.Queries, ids []string) (map[string]*customerData, error) {
	all := map[string]*customerData{}
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		if err := loadBatch(ctx, q, batch, all); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func loadBatch(ctx context.Context, q *db.Queries, ids []string, all map[string]*customerData) error {
	customers, err := q.CustomersIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load customers: %w", err)
	}
	for _, c := range customers {
		all[c.ID] = &customerData{
			customer: c,
			history:  map[string]map[string][]db.StatusHistory{},
		}
	}
	each := func(customerID string, add func(*customerData)) {
		if d := all[customerID]; d != nil {
			add(d)
		}
	}
	deposits, err := q.DepositsIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load deposits: %w", err)
	}
	for _, r := range deposits {
		each(r.CustomerID, func(d *customerData) { d.deposits = append(d.deposits, r) })
	}
	bets, err := q.BetsIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load bets: %w", err)
	}
	for _, r := range bets {
		each(r.CustomerID, func(d *customerData) { d.bets = append(d.bets, r) })
	}
	ledger, err := q.LedgerEntriesIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load ledger: %w", err)
	}
	for _, r := range ledger {
		each(r.CustomerID, func(d *customerData) { d.ledger = append(d.ledger, r) })
	}
	bonuses, err := q.BonusesIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load bonuses: %w", err)
	}
	for _, r := range bonuses {
		each(r.CustomerID, func(d *customerData) { d.bonuses = append(d.bonuses, r) })
	}
	alerts, err := q.RiskAlertsIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load risk alerts: %w", err)
	}
	for _, r := range alerts {
		each(r.CustomerID, func(d *customerData) { d.alerts = append(d.alerts, r) })
	}
	payouts, err := q.PayoutHistoryIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load payout history: %w", err)
	}
	for _, r := range payouts {
		each(r.CustomerID, func(d *customerData) { d.payouts = append(d.payouts, r) })
	}
	ours, err := q.PastWithdrawalsIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load past withdrawals: %w", err)
	}
	for _, r := range ours {
		each(r.CustomerID, func(d *customerData) { d.ours = append(d.ours, r) })
	}
	shared, err := q.SharedPaymentMethodsIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load shared payment methods: %w", err)
	}
	for _, r := range shared {
		each(r.OwnerID, func(d *customerData) { d.sharedMethods = append(d.sharedMethods, r) })
	}
	devices, err := q.SharedDevicesIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load shared devices: %w", err)
	}
	for _, r := range devices {
		each(r.OwnerID, func(d *customerData) { d.sharedDevices = append(d.sharedDevices, r) })
	}
	history, err := q.StatusHistoryIn(ctx, ids)
	if err != nil {
		return fmt.Errorf("load status history: %w", err)
	}
	for _, h := range history {
		each(h.CustomerID, func(d *customerData) {
			if d.history[h.Subject] == nil {
				d.history[h.Subject] = map[string][]db.StatusHistory{}
			}
			d.history[h.Subject][h.SubjectID] = append(d.history[h.Subject][h.SubjectID], h)
		})
	}
	return nil
}

// NotScored is a row the backtest can't judge fairly, and why. It is never counted as clean.
type NotScored struct {
	Row          int    `json:"row"`
	WithdrawalID string `json:"withdrawal_id"`
	CustomerID   string `json:"customer_id"`
	Code         string `json:"code"`
	Message      string `json:"message"`
}

// statusAt is the status a row held at a moment: the latest change at or before it. A row with
// no recorded history (data from before history was kept) counts its current status as having
// held since it was created. If every recorded change comes after the moment, the status then
// is known only where it can't have been anything else (see earlierStatus); otherwise ok is false.
func (d *customerData) statusAt(subject, id, current string, at time.Time) (string, bool) {
	changes := d.history[subject][id]
	if len(changes) == 0 {
		return current, true
	}
	if changes[0].Since.After(at) {
		earlier, known := earlierStatus[subject][changes[0].Status]
		return earlier, known
	}
	status := ""
	for _, change := range changes { // Oldest first.
		if change.Since.After(at) {
			break
		}
		status = change.Status
	}
	return status, true
}

// earlierStatus is what a status must have been before its first recorded change, where only
// one answer is possible: a chargeback or a reversal can only hit a deposit that went through.
var earlierStatus = map[string]map[string]string{
	"deposit": {"charged_back": "settled", "reversed": "settled"},
}

// asOf builds the customer as the checks would have seen them when the row was requested: only
// rows that existed then, each with the status it held then, and the wallet balance then.
// Anything that can't be known about that moment makes the row not scored, never clean.
func asOf(d *customerData, methods map[string]db.PaymentMethod, row Row) (investigation.CustomerContext, *NotScored) {
	at := row.RequestedAt
	skip := func(code, message string) (investigation.CustomerContext, *NotScored) {
		return investigation.CustomerContext{}, &NotScored{
			Row: row.Line, WithdrawalID: row.WithdrawalID, CustomerID: row.CustomerID, Code: code, Message: message,
		}
	}
	if d == nil {
		return skip("no_customer_data", "No data has been ingested for this customer, so the row can't be judged.")
	}
	if d.customer.CreatedAt.After(at) {
		return skip("no_customer_data", "This customer's data starts after the request time, so the row can't be judged.")
	}
	method, ok := methods[row.PayoutMethodID]
	if !ok {
		return skip("unknown_payout_method", "This payout method isn't on file.")
	}
	if method.CreatedAt.After(at) {
		return skip("payout_method_added_later", "The payout method was added after the request time.")
	}
	unknown := func(what string) (investigation.CustomerContext, *NotScored) {
		return skip("status_unknown_at_time",
			fmt.Sprintf("The %s changed after the request time, and what it was before isn't on file.", what))
	}

	c := investigation.CustomerContext{Customer: d.customer, PayoutMethod: method}
	if c.Customer.KycStatus, ok = d.statusAt("kyc", d.customer.ID, d.customer.KycStatus, at); !ok {
		return unknown("KYC status")
	}
	if c.Customer.AccountStatus, ok = d.statusAt("account", d.customer.ID, d.customer.AccountStatus, at); !ok {
		return unknown("account status")
	}
	for _, r := range d.deposits {
		if r.CreatedAt.After(at) {
			continue
		}
		if r.Status, ok = d.statusAt("deposit", r.ID, r.Status, at); !ok {
			return unknown("status of deposit " + r.ID)
		}
		c.Deposits = append(c.Deposits, r)
	}
	for _, r := range d.bets {
		if r.PlacedAt.After(at) {
			continue
		}
		if r.Status, ok = d.statusAt("bet", r.ID, r.Status, at); !ok {
			return unknown("status of bet " + r.ID)
		}
		c.Bets = append(c.Bets, r)
	}
	for _, r := range d.bonuses {
		if r.GrantedAt.After(at) {
			continue
		}
		if r.Status, ok = d.statusAt("bonus", r.ID, r.Status, at); !ok {
			return unknown("status of bonus " + r.ID)
		}
		c.Bonuses = append(c.Bonuses, r)
	}
	for _, r := range d.alerts {
		if r.CreatedAt.After(at) {
			continue
		}
		if r.Status, ok = d.statusAt("risk_alert", r.ID, r.Status, at); !ok {
			return unknown("status of risk alert " + r.ID)
		}
		c.Alerts = append(c.Alerts, r)
	}

	// The ledger as it stood, plus this withdrawal's own reserve, which the wallet makes at the
	// moment of the request. The balance then is today's less everything entered since.
	var later int64
	for _, e := range d.ledger {
		own := e.WithdrawalReference != nil && *e.WithdrawalReference == row.WithdrawalID &&
			e.Kind == "withdrawal_reserve"
		if e.CreatedAt.After(at) && !own {
			later += e.AmountCents
			continue
		}
		c.Ledger = append(c.Ledger, e)
	}
	c.Customer.BalanceCents = d.customer.BalanceCents - later

	seen := map[string]bool{}
	for _, s := range d.sharedMethods {
		if s.OwnCreatedAt.After(at) || s.PaymentMethod.CreatedAt.After(at) || seen[s.PaymentMethod.ID] {
			continue
		}
		seen[s.PaymentMethod.ID] = true
		c.Links = append(c.Links, investigation.Link{
			CustomerID: s.PaymentMethod.CustomerID, Via: "payment method", Value: s.PaymentMethod.Fingerprint,
		})
	}
	for _, s := range d.sharedDevices {
		c.Links = append(c.Links, investigation.Link{CustomerID: s.CustomerID, Via: "device", Value: s.DeviceID})
	}

	for _, p := range d.payouts {
		if p.RequestedAt.After(at) {
			continue
		}
		paid := p.PaidAt
		c.PastRequests = append(c.PastRequests, investigation.PastRequest{
			AmountCents: p.AmountCents, RequestedAt: p.RequestedAt, PaidAt: &paid,
		})
	}
	for _, w := range d.ours {
		if w.ExternalReference == row.WithdrawalID || w.RequestedAt.After(at) {
			continue
		}
		var paidAt *time.Time
		if w.Status == domain.StatusPaid && !w.StatusChangedAt.After(at) {
			changed := w.StatusChangedAt
			paidAt = &changed
		}
		c.PastRequests = append(c.PastRequests, investigation.PastRequest{
			AmountCents: w.AmountCents, RequestedAt: w.RequestedAt, PaidAt: paidAt,
		})
	}
	slices.SortFunc(c.PastRequests, func(a, b investigation.PastRequest) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return c, nil
}
