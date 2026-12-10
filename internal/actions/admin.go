// Package actions handles account actions: a case proposes one (restrict, unrestrict, add a
// flag, add a note, or reject the customer's pending withdrawals) with its evidence; a person
// allowed to approve it does; and only then is it written back to the operator's admin system,
// by a worker, after the approval commits. Reconcile compares the operator's account state with
// what was approved. Nothing here acts on an account without a person's approval.
package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Change is one action as the operator's admin receives it.
type Change struct {
	IdempotencyKey uuid.UUID `json:"idempotency_key"` // Same key, same change: applied once.
	ActionID       uuid.UUID `json:"action_id"`
	CustomerID     string    `json:"customer_id"`
	Action         string    `json:"action"` // restrict, unrestrict, add_flag, add_note, void_promo
	Flag           string    `json:"flag,omitempty"`
	Note           string    `json:"note,omitempty"`
	BonusID        string    `json:"bonus_id,omitempty"` // For void_promo: the bonus to void.
}

// Account is a customer's account as the operator's admin shows it.
type Account struct {
	CustomerID string   `json:"customer_id"`
	Status     string   `json:"status"` // active, restricted, closed
	Flags      []string `json:"flags"`
	// Bonuses the admin has voided; their promo money is taken back by the operator.
	VoidedBonuses []string `json:"voided_bonuses"`
}

// Applied is the operator's confirmed answer to a change. Only this marks an action applied.
type Applied struct {
	Outcome string          `json:"outcome"` // applied, already_in_state, customer_closed
	Account Account         `json:"account"`
	Raw     json.RawMessage `json:"raw"` // The response as sent, kept as proof.
}

// OperatorAdmin is the operator's admin system (a back office or equivalent). Any error means the change
// is not known to have landed: it's retried, never assumed done.
type OperatorAdmin interface {
	Name() string
	Mode() string // "api", or "manual": a person applies it in the admin and confirms.
	Apply(ctx context.Context, change Change) (Applied, error)
	Account(ctx context.Context, customerID string) (Account, error)
}

// Manual is for an operator whose admin has no API: each approved action becomes a task for a
// person to apply in the admin and confirm here. Reconcile can't read the admin either.
type Manual struct{}

func (Manual) Name() string { return "manual" }
func (Manual) Mode() string { return "manual" }
func (Manual) Apply(context.Context, Change) (Applied, error) {
	return Applied{}, errors.New("manual mode: a person applies this in the admin")
}
func (Manual) Account(context.Context, string) (Account, error) {
	return Account{}, errors.New("manual mode: the admin can't be read")
}

// Fault is how the simulated admin misbehaves, for the demo and tests.
type Fault string

const (
	Healthy    Fault = "healthy"
	TimingOut  Fault = "timeout"     // Every call times out.
	APIChanged Fault = "api_changed" // Answers in a shape the adapter doesn't know.
	// LostReply applies the change, then the reply never arrives: the retry must not apply it twice.
	LostReply Fault = "lost_reply"
)

var Faults = []Fault{Healthy, TimingOut, APIChanged, LostReply}

// AdminSimulator is the demo's operator admin, with accounts with a status, flags
// and notes, and an idempotency key on every change. Its state is in the sim_admin_* tables,
// apart from ours; an account it hasn't seen starts from the customer's ingested status.
type AdminSimulator struct {
	Pool *pgxpool.Pool
	Now  func() time.Time

	mu    sync.Mutex
	fault Fault
}

func (n *AdminSimulator) Name() string { return "admin-simulator" }
func (n *AdminSimulator) Mode() string { return "api" }

func (n *AdminSimulator) SetFault(f Fault) error {
	if !slices.Contains(Faults, f) {
		return fmt.Errorf("unknown fault %q", f)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fault = f
	return nil
}

func (n *AdminSimulator) Fault() Fault {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fault == "" {
		return Healthy
	}
	return n.fault
}

var errTimeout = errors.New("admin simulator: request timed out after 10s")

func (n *AdminSimulator) Apply(ctx context.Context, change Change) (Applied, error) {
	fault := n.Fault()
	switch fault {
	case TimingOut:
		return Applied{}, errTimeout
	case APIChanged:
		return Applied{}, errors.New(`admin simulator: unexpected response {"v2_result":"ok"}: unknown shape, not treated as success`)
	}
	var out Applied
	err := store.InTx(ctx, n.Pool, func(q *db.Queries) error {
		// A key seen before returns its first answer: the change is never applied twice.
		if seen, err := store.Optional(q.SimAdminRequest(ctx, change.IdempotencyKey)); err != nil || seen != nil {
			if seen != nil {
				err = json.Unmarshal(seen.Response, &out)
			}
			return err
		}
		account, notes, err := n.load(ctx, q, change.CustomerID)
		if err != nil {
			return err
		}
		out = apply(&account, &notes, change)
		if out.Outcome == "applied" {
			notesRaw, _ := json.Marshal(notes)
			err := q.SimAdminUpsertAccount(ctx, db.SimAdminUpsertAccountParams{
				CustomerID: account.CustomerID, Status: account.Status, Flags: account.Flags,
				Notes: notesRaw, UpdatedAt: n.now(), VoidedBonuses: account.VoidedBonuses,
			})
			if err != nil {
				return err
			}
		}
		out.Raw, _ = json.Marshal(map[string]any{"result": out.Outcome, "account": account, "request_id": change.IdempotencyKey})
		response, _ := json.Marshal(out)
		request, _ := json.Marshal(change)
		return q.SimAdminInsertRequest(ctx, db.SimAdminInsertRequestParams{
			IdempotencyKey: change.IdempotencyKey, CustomerID: change.CustomerID,
			Request: request, Response: response, ReceivedAt: n.now(),
		})
	})
	if err != nil {
		return Applied{}, err
	}
	if fault == LostReply {
		return Applied{}, errTimeout
	}
	return out, nil
}

func apply(account *Account, notes *[]string, change Change) Applied {
	if account.Status == "closed" {
		return Applied{Outcome: "customer_closed", Account: *account}
	}
	before := account.Status + fmt.Sprint(account.Flags) + fmt.Sprint(len(*notes)) + fmt.Sprint(account.VoidedBonuses)
	switch change.Action {
	case "restrict":
		account.Status = "restricted"
	case "unrestrict":
		account.Status = "active"
	case "add_flag":
		if !slices.Contains(account.Flags, change.Flag) {
			account.Flags = append(account.Flags, change.Flag)
			slices.Sort(account.Flags)
		}
	case "add_note":
		*notes = append(*notes, change.Note)
	case "void_promo":
		if !slices.Contains(account.VoidedBonuses, change.BonusID) {
			account.VoidedBonuses = append(account.VoidedBonuses, change.BonusID)
			slices.Sort(account.VoidedBonuses)
		}
	}
	if before == account.Status+fmt.Sprint(account.Flags)+fmt.Sprint(len(*notes))+fmt.Sprint(account.VoidedBonuses) {
		return Applied{Outcome: "already_in_state", Account: *account}
	}
	return Applied{Outcome: "applied", Account: *account}
}

func (n *AdminSimulator) Account(ctx context.Context, customerID string) (Account, error) {
	if n.Fault() == TimingOut {
		return Account{}, errTimeout
	}
	var account Account
	err := store.InTx(ctx, n.Pool, func(q *db.Queries) error {
		var err error
		account, _, err = n.load(ctx, q, customerID)
		return err
	})
	return account, err
}

// Close closes an account in the simulated admin: the demo's "closed between approval and
// write-back".
func (n *AdminSimulator) Close(ctx context.Context, customerID string) error {
	return n.set(ctx, customerID, func(a *Account) { a.Status = "closed" })
}

// Drift changes an account behind our back: restricted or unrestricted in the admin directly,
// so reconcile has something to find.
func (n *AdminSimulator) Drift(ctx context.Context, customerID, status string) error {
	return n.set(ctx, customerID, func(a *Account) { a.Status = status })
}

func (n *AdminSimulator) set(ctx context.Context, customerID string, change func(*Account)) error {
	return store.InTx(ctx, n.Pool, func(q *db.Queries) error {
		account, notes, err := n.load(ctx, q, customerID)
		if err != nil {
			return err
		}
		change(&account)
		notesRaw, _ := json.Marshal(notes)
		return q.SimAdminUpsertAccount(ctx, db.SimAdminUpsertAccountParams{
			CustomerID: customerID, Status: account.Status, Flags: account.Flags, Notes: notesRaw, UpdatedAt: n.now(), VoidedBonuses: account.VoidedBonuses,
		})
	})
}

func (n *AdminSimulator) load(ctx context.Context, q *db.Queries, customerID string) (Account, []string, error) {
	row, err := store.Optional(q.SimAdminAccount(ctx, customerID))
	if err != nil {
		return Account{}, nil, err
	}
	if row != nil {
		var notes []string
		if err := json.Unmarshal(row.Notes, &notes); err != nil {
			return Account{}, nil, err
		}
		return Account{CustomerID: customerID, Status: row.Status, Flags: append([]string{}, row.Flags...),
			VoidedBonuses: append([]string{}, row.VoidedBonuses...)}, notes, nil
	}
	customer, err := store.Optional(q.GetCustomer(ctx, customerID))
	if err != nil {
		return Account{}, nil, err
	}
	if customer == nil {
		return Account{}, nil, fmt.Errorf("admin simulator: no account %s", customerID)
	}
	status := "active"
	switch customer.AccountStatus {
	case "restricted", "suspended", "frozen":
		status = "restricted"
	case "closed":
		status = "closed"
	}
	return Account{CustomerID: customerID, Status: status, Flags: []string{}, VoidedBonuses: []string{}}, []string{}, nil
}

func (n *AdminSimulator) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now().UTC()
}
