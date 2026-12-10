package processor

import (
	"context"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
)

// Evidence is everything known about one unknown status word, each number from one query over
// the facts on file, so each can be checked. No model is involved in any of it.
type Evidence struct {
	Adapter            string             `json:"adapter"`
	Word               string             `json:"word"`
	FirstSeen          *time.Time         `json:"first_seen"`
	LastSeen           *time.Time         `json:"last_seen"`
	DepositEvents      int64              `json:"deposit_events"`
	Deposits           int64              `json:"deposits"`
	Customers          int64              `json:"customers"`
	DollarsCents       int64              `json:"amount_cents"`
	PayoutEvents       int                `json:"payout_events"`
	BlockedWithdrawals int64              `json:"open_withdrawals_blocked"`
	Rows               []EvidenceRow      `json:"rows"`
	Recognized         map[Kind][]Mapping `json:"recognized"`
	MapVersion         int32              `json:"status_map_version"`
}

// EvidenceRow is one deposit carrying the word: what the processor said before, and since when.
type EvidenceRow struct {
	Record         string     `json:"record"` // How a drafted claim cites this row: "deposit:<id>".
	DepositID      string     `json:"deposit_id"`
	CustomerID     *string    `json:"customer_id"`
	AmountCents    int64      `json:"amount_cents"`
	SeenAt         time.Time  `json:"seen_at"`
	PreviousState  *string    `json:"previous_state"` // Null when the processor never reported on it before.
	PreviousSince  *time.Time `json:"previous_since"`
	OperatorStatus string     `json:"operator_status"`
}

// Mapping is a word the adapter does recognise, and what it means.
type Mapping struct {
	Word    string    `json:"word"`
	Meaning Canonical `json:"meaning"`
}

// EvidenceRecords are the names a drafted claim may cite besides a row.
var EvidenceRecords = []string{"first_seen", "last_seen", "deposit_events", "deposits", "customers",
	"amount_cents", "payout_events", "open_withdrawals_blocked", "recognized"}

func BuildEvidence(ctx context.Context, q *db.Queries, adapter Adapter, word string, caseID uuid.UUID) (Evidence, error) {
	name := adapter.Info().Name
	current, err := Current(ctx, q, adapter)
	if err != nil {
		return Evidence{}, err
	}
	evidence := Evidence{Adapter: name, Word: word, Recognized: map[Kind][]Mapping{}, MapVersion: current.Version, Rows: []EvidenceRow{}}
	for _, kind := range []Kind{KindDeposit, KindPayout} {
		for _, w := range current.Statuses.Words(kind) {
			evidence.Recognized[kind] = append(evidence.Recognized[kind], Mapping{Word: w, Meaning: current.Statuses[kind][w]})
		}
	}
	summary, err := q.UnknownStatusEvidence(ctx, db.UnknownStatusEvidenceParams{Adapter: name, RawStatus: word})
	if err != nil {
		return Evidence{}, err
	}
	evidence.DepositEvents, evidence.Deposits, evidence.Customers = summary.Events, summary.Deposits, summary.Customers
	evidence.DollarsCents = summary.DollarsCents
	if summary.Events > 0 {
		evidence.FirstSeen, evidence.LastSeen = &summary.FirstSeen, &summary.LastSeen
	}
	rows, err := q.UnknownStatusDeposits(ctx, db.UnknownStatusDepositsParams{Adapter: name, RawStatus: word})
	if err != nil {
		return Evidence{}, err
	}
	for _, row := range rows {
		r := EvidenceRow{
			Record: "deposit:" + *row.DepositID, DepositID: *row.DepositID, CustomerID: row.CustomerID,
			AmountCents: row.AmountCents, SeenAt: row.RecordedAt, PreviousState: row.PreviousState,
			OperatorStatus: row.OperatorStatus,
		}
		if row.PreviousState != nil {
			at := row.PreviousSince
			r.PreviousSince = &at
		}
		evidence.Rows = append(evidence.Rows, r)
	}
	payouts, err := q.UnknownPayoutEvents(ctx, db.UnknownPayoutEventsParams{Adapter: name, RawStatus: word})
	if err != nil {
		return Evidence{}, err
	}
	evidence.PayoutEvents = len(payouts)
	for _, pe := range payouts {
		if evidence.FirstSeen == nil || pe.ReceivedAt.Before(*evidence.FirstSeen) {
			at := pe.ReceivedAt
			evidence.FirstSeen = &at
		}
		if evidence.LastSeen == nil || pe.ReceivedAt.After(*evidence.LastSeen) {
			at := pe.ReceivedAt
			evidence.LastSeen = &at
		}
	}
	if evidence.BlockedWithdrawals, err = q.BlockedOpenWithdrawals(ctx, caseID); err != nil {
		return Evidence{}, err
	}
	return evidence, nil
}
