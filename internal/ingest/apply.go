package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
	"payoutreview/internal/trades"
)

type Result struct {
	CustomerID string `json:"customer_id"`
	Counts     Counts `json:"counts"`
	// Alert cases raised before this customer was on file, linked to them now.
	AlertsLinked int `json:"alerts_linked"`
	// Trade review cases the snapshot's trades opened or added a run to.
	TradeReviews *trades.Checked `json:"trade_reviews"`
}

// Apply writes one snapshot. Call it inside a transaction: any refusal leaves nothing written.
func Apply(ctx context.Context, q *db.Queries, actor lifecycle.Actor, customerID string, s Snapshot) (Result, error) {
	customerID = strings.TrimSpace(customerID)
	if problems := s.Problems(customerID); len(problems) > 0 {
		return Result{}, domain.Invalid(problems...)
	}
	if err := checkMethodsAreOwn(ctx, q, customerID, s); err != nil {
		return Result{}, err
	}

	err := q.UpsertCustomer(ctx, db.UpsertCustomerParams{
		ID: customerID, FullName: s.FullName, KycStatus: s.KYCStatus, AccountStatus: s.AccountStatus,
		BalanceCents: s.BalanceCents, CreatedAt: s.CreatedAt,
	})
	if err != nil {
		return Result{}, fmt.Errorf("upsert customer: %w", err)
	}
	if s.LoginID != nil {
		if err := linkLogin(ctx, q, customerID, *s.LoginID); err != nil {
			return Result{}, err
		}
	}
	if err := writeAddress(ctx, q, customerID, s.Address); err != nil {
		return Result{}, err
	}
	if err := writeRows(ctx, q, customerID, s); err != nil {
		return Result{}, err
	}
	if err := writeLedger(ctx, q, customerID, s.LedgerEntries); err != nil {
		return Result{}, err
	}
	if err := recordStatuses(ctx, q, customerID, s); err != nil {
		return Result{}, err
	}

	linked, err := linkAlerts(ctx, q, actor, customerID)
	if err != nil {
		return Result{}, err
	}
	counts := s.Counts()
	if err := record(ctx, q, actor, customerID, s, counts); err != nil {
		return Result{}, err
	}
	return Result{CustomerID: customerID, Counts: counts, AlertsLinked: linked}, nil
}

// checkMethodsAreOwn: deposits and payouts use this customer's methods, sent now or earlier.
// A card shared with someone else is a separate method row with the same fingerprint.
func checkMethodsAreOwn(ctx context.Context, q *db.Queries, customerID string, s Snapshot) error {
	sent := make(map[string]bool, len(s.PaymentMethods))
	for _, m := range s.PaymentMethods {
		sent[m.ID] = true
	}
	var problems []domain.Problem
	check := func(field, methodID string) error {
		if sent[methodID] {
			return nil
		}
		stored, err := store.Optional(q.GetPaymentMethod(ctx, methodID))
		if err != nil {
			return err
		}
		if stored == nil || stored.CustomerID != customerID {
			problems = append(problems, domain.Problem{
				Field: field, Code: "unknown_payment_method",
				Message: "Must be one of this customer's payment methods.",
			})
		}
		return nil
	}
	for i, d := range s.Deposits {
		if err := check(fmt.Sprintf("deposits[%d].payment_method_id", i), d.PaymentMethodID); err != nil {
			return err
		}
	}
	for i, h := range s.PayoutHistory {
		if err := check(fmt.Sprintf("payout_history[%d].payment_method_id", i), h.PaymentMethodID); err != nil {
			return err
		}
	}
	if len(problems) > 0 {
		return domain.Invalid(problems...)
	}
	return nil
}

// linkLogin records the customer's identity-service user, refusing one already used otherwise.
func linkLogin(ctx context.Context, q *db.Queries, customerID, loginID string) error {
	if err := q.InsertCustomerLogin(ctx, db.InsertCustomerLoginParams{ID: loginID, CustomerID: &customerID}); err != nil {
		return fmt.Errorf("insert login: %w", err)
	}
	user, err := q.GetUser(ctx, loginID)
	if err != nil {
		return fmt.Errorf("read login: %w", err)
	}
	if user.Role != domain.RoleCustomer || user.CustomerID == nil || *user.CustomerID != customerID {
		return domain.Conflict(domain.Problem{
			Field: "login_id", Code: "login_taken", Message: "This user ID already belongs to someone else.",
		})
	}
	return nil
}

// owned turns "no row returned" from a guarded upsert into a refusal naming the row.
func owned(field string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Conflict(domain.Problem{
			Field: field, Code: "belongs_to_another_customer",
			Message: "This ID is already on file for a different customer.",
		})
	}
	return err
}

func writeRows(ctx context.Context, q *db.Queries, customerID string, s Snapshot) error {
	for i, m := range s.PaymentMethods {
		_, err := q.UpsertPaymentMethod(ctx, db.UpsertPaymentMethodParams{
			ID: m.ID, CustomerID: customerID, Kind: m.Kind, HolderName: m.HolderName,
			HolderType: m.HolderType, Fingerprint: m.Fingerprint,
			OwnershipVerified: m.OwnershipVerified, CreatedAt: m.CreatedAt,
		})
		if err := owned(fmt.Sprintf("payment_methods[%d].id", i), err); err != nil {
			return err
		}
	}
	for _, device := range s.DeviceIDs {
		if err := q.InsertDevice(ctx, db.InsertDeviceParams{CustomerID: customerID, DeviceID: device}); err != nil {
			return fmt.Errorf("insert device: %w", err)
		}
	}
	for i, d := range s.Deposits {
		_, err := q.UpsertDeposit(ctx, db.UpsertDepositParams{
			ID: d.ID, CustomerID: customerID, PaymentMethodID: d.PaymentMethodID,
			AmountCents: d.AmountCents, Status: d.Status, CreatedAt: d.CreatedAt,
			Processor: d.Processor, ProcessorTransactionID: d.ProcessorTransactionID,
		})
		if err := owned(fmt.Sprintf("deposits[%d].id", i), err); err != nil {
			return err
		}
	}
	for i, b := range s.Bets {
		_, err := q.UpsertBet(ctx, db.UpsertBetParams{
			ID: b.ID, CustomerID: customerID, StakeCents: b.StakeCents, Status: b.Status, PlacedAt: b.PlacedAt,
		})
		if err := owned(fmt.Sprintf("bets[%d].id", i), err); err != nil {
			return err
		}
	}
	for i, b := range s.Bonuses {
		_, err := q.UpsertBonus(ctx, db.UpsertBonusParams{
			ID: b.ID, CustomerID: customerID, AmountCents: b.AmountCents,
			WageringRequiredCents: b.WageringRequiredCents, WageredCents: b.WageredCents,
			Status: b.Status, GrantedAt: b.GrantedAt, PromoID: b.PromoID,
		})
		if err := owned(fmt.Sprintf("bonuses[%d].id", i), err); err != nil {
			return err
		}
	}
	for i, a := range s.RiskAlerts {
		_, err := q.UpsertRiskAlert(ctx, db.UpsertRiskAlertParams{
			ID: a.ID, CustomerID: customerID, Kind: a.Kind, Status: a.Status, CreatedAt: a.CreatedAt,
		})
		if err := owned(fmt.Sprintf("risk_alerts[%d].id", i), err); err != nil {
			return err
		}
	}
	for i, h := range s.PayoutHistory {
		_, err := q.UpsertPayoutHistory(ctx, db.UpsertPayoutHistoryParams{
			ID: h.ID, CustomerID: customerID, PaymentMethodID: h.PaymentMethodID,
			AmountCents: h.AmountCents, RequestedAt: h.RequestedAt, PaidAt: h.PaidAt,
		})
		if err := owned(fmt.Sprintf("payout_history[%d].id", i), err); err != nil {
			return err
		}
	}
	return nil
}

// writeLedger inserts new entries; a resent one must match what is stored exactly.
func writeLedger(ctx context.Context, q *db.Queries, customerID string, entries []LedgerEntry) error {
	for i, e := range entries {
		err := q.InsertLedgerEntry(ctx, db.InsertLedgerEntryParams{
			ExternalID: &e.ID, CustomerID: customerID, Kind: e.Kind, AmountCents: e.AmountCents,
			DepositID: e.DepositID, BetID: e.BetID, BonusID: e.BonusID,
			WithdrawalReference: e.WithdrawalReference, CreatedAt: e.CreatedAt,
		})
		if err != nil {
			return fmt.Errorf("insert ledger entry: %w", err)
		}
		stored, err := q.GetLedgerEntryByExternalID(ctx, &e.ID)
		if err != nil {
			return fmt.Errorf("read ledger entry: %w", err)
		}
		if !sameEntry(stored, customerID, e) {
			return domain.Conflict(domain.Problem{
				Field: fmt.Sprintf("ledger_entries[%d]", i), Code: "ledger_entry_changed",
				Message: "A ledger entry can't change once sent. Send a new entry to correct it.",
			})
		}
	}
	return nil
}

func sameEntry(stored db.LedgerEntry, customerID string, e LedgerEntry) bool {
	return stored.CustomerID == customerID &&
		stored.Kind == e.Kind &&
		stored.AmountCents == e.AmountCents &&
		equalOptional(stored.DepositID, e.DepositID) &&
		equalOptional(stored.BetID, e.BetID) &&
		equalOptional(stored.BonusID, e.BonusID) &&
		equalOptional(stored.WithdrawalReference, e.WithdrawalReference) &&
		// Postgres keeps microseconds, so compare at that precision.
		stored.CreatedAt.Equal(e.CreatedAt.Truncate(time.Microsecond))
}

func equalOptional(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// recordStatuses adds each status that differs from the latest on file to status_history, so a
// backtest can tell what a status was on any past date.
func recordStatuses(ctx context.Context, q *db.Queries, customerID string, s Snapshot) error {
	type status struct {
		subject, id, value string
		since              *time.Time
		created            time.Time
	}
	all := []status{
		{"kyc", customerID, s.KYCStatus, s.KYCStatusSince, s.CreatedAt},
		{"account", customerID, s.AccountStatus, s.AccountStatusSince, s.CreatedAt},
	}
	for _, d := range s.Deposits {
		all = append(all, status{"deposit", d.ID, d.Status, d.StatusSince, d.CreatedAt})
	}
	for _, b := range s.Bets {
		all = append(all, status{"bet", b.ID, b.Status, b.StatusSince, b.PlacedAt})
	}
	for _, b := range s.Bonuses {
		all = append(all, status{"bonus", b.ID, b.Status, b.StatusSince, b.GrantedAt})
	}
	for _, a := range s.RiskAlerts {
		all = append(all, status{"risk_alert", a.ID, a.Status, a.StatusSince, a.CreatedAt})
	}
	for _, st := range all {
		since := pgtype.Timestamptz{}
		if st.since != nil {
			since = pgtype.Timestamptz{Time: *st.since, Valid: true}
		}
		err := q.RecordStatus(ctx, db.RecordStatusParams{
			CustomerID: customerID, Subject: st.subject, SubjectID: st.id, Status: st.value,
			Since: since, CreatedAt: st.created,
		})
		if err != nil {
			return fmt.Errorf("record %s %s status: %w", st.subject, st.id, err)
		}
	}
	return nil
}

// record keeps who sent what: the counts, and a hash of the snapshot as received.
func record(ctx context.Context, q *db.Queries, actor lifecycle.Actor, customerID string, s Snapshot, counts Counts) error {
	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	countsJSON, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	return q.InsertIngestEvent(ctx, db.InsertIngestEventParams{
		CustomerID: customerID, ActorID: actor.ID, TraceID: actor.TraceID,
		BodyHash: hex.EncodeToString(digest[:]), Counts: countsJSON,
	})
}
