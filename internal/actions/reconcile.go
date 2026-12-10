package actions

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// expected is what one account should look like after every action the operator confirmed.
type expected struct {
	status       string               // active or restricted; "" when no restrict/unrestrict was applied
	statusAction uuid.UUID            // The action that set it.
	flags        map[string]uuid.UUID // Each flag we added, and the action that added it.
	voided       map[string]uuid.UUID // Each bonus we voided, and the action that voided it.
}

// Reconciled counts one pass.
type Reconciled struct {
	Accounts   int    `json:"accounts"`
	Findings   int    `json:"new_findings"`
	Unreadable int    `json:"unreadable"`
	Skipped    string `json:"skipped,omitempty"`
}

// Reconcile compares the operator's account state with what we approved and the operator
// confirmed, raising a finding on any difference, either way: restricted where we unrestricted,
// active where we restricted, a flag we added that is gone.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, admin OperatorAdmin, now time.Time) (Reconciled, error) {
	if admin.Mode() == "manual" {
		return Reconciled{Skipped: "manual mode: the operator's admin can't be read"}, nil
	}
	var confirmed []db.ConfirmedActionsRow
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		confirmed, err = q.ConfirmedActions(ctx)
		return err
	})
	if err != nil {
		return Reconciled{}, err
	}
	want := map[string]*expected{}
	var customers []string
	for _, row := range confirmed {
		a := row.AccountAction
		e := want[a.CustomerID]
		if e == nil {
			e = &expected{flags: map[string]uuid.UUID{}, voided: map[string]uuid.UUID{}}
			want[a.CustomerID] = e
			customers = append(customers, a.CustomerID)
		}
		switch a.Action {
		case "restrict":
			e.status, e.statusAction = "restricted", a.ID
		case "unrestrict":
			e.status, e.statusAction = "active", a.ID
		case "add_flag":
			e.flags[*a.Flag] = a.ID
		case "void_promo":
			e.voided[*a.BonusID] = a.ID
		}
	}
	slices.Sort(customers)
	out := Reconciled{Accounts: len(customers)}
	for _, customerID := range customers {
		account, err := admin.Account(ctx, customerID)
		if err != nil {
			out.Unreadable++ // Not a finding: unknown is not a mismatch. The next pass tries again.
			continue
		}
		e := want[customerID]
		type mismatch struct {
			field, expected, actual string
			action                  uuid.UUID
		}
		var found []mismatch
		if e.status != "" && account.Status != e.status {
			found = append(found, mismatch{"status", e.status, account.Status, e.statusAction})
		}
		for flag, action := range e.flags {
			if !slices.Contains(account.Flags, flag) {
				found = append(found, mismatch{"flag:" + flag, "present", "missing", action})
			}
		}
		for bonus, action := range e.voided {
			if !slices.Contains(account.VoidedBonuses, bonus) {
				found = append(found, mismatch{"voided_bonus:" + bonus, "voided", "not voided", action})
			}
		}
		slices.SortFunc(found, func(a, b mismatch) int { return compareStrings(a.field, b.field) })
		err = store.InTx(ctx, pool, func(q *db.Queries) error {
			for _, m := range found {
				message := fmt.Sprintf("We approved %s = %s; the operator's admin shows %s.", m.field, m.expected, m.actual)
				row, err := store.Optional(q.InsertAccountFinding(ctx, db.InsertAccountFindingParams{
					CustomerID: customerID, ActionID: &m.action, Field: m.field, Expected: m.expected, Actual: m.actual,
					Message: message, DetectedAt: now,
				}))
				if err != nil {
					return err
				}
				if row == nil {
					continue // Already found.
				}
				out.Findings++
				err = lifecycle.Record(ctx, q, m.action, lifecycle.Actor{ID: "reconciler"}, domain.ActionAccountMismatchFound,
					map[string]any{"field": m.field, "expected": m.expected, "actual": m.actual, "finding_id": row.ID})
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
