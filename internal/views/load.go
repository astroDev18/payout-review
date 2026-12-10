package views

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// LoadWithdrawal returns the withdrawal, or a 404 so its existence never leaks to a caller who
// may not see it. With forUpdate, the row stays locked until the transaction ends.
func LoadWithdrawal(ctx context.Context, q *db.Queries, id uuid.UUID, forUpdate bool) (db.WithdrawalCase, error) {
	load := q.GetWithdrawal
	if forUpdate {
		load = func(ctx context.Context, id uuid.UUID) (db.WithdrawalCase, error) { return LockWithdrawal(ctx, q, id) }
	}
	withdrawal, err := store.Optional(load(ctx, id))
	if err != nil {
		return db.WithdrawalCase{}, fmt.Errorf("load withdrawal %s: %w", id, err)
	}
	if withdrawal == nil {
		return db.WithdrawalCase{}, NotFound(id)
	}
	return *withdrawal, nil
}

// LockWithdrawal locks the withdrawal's case row until the transaction ends, so concurrent moves
// on one withdrawal queue up, then reads it. The case row is what moves; the request row never
// changes, and the app role can't lock it (row locks need UPDATE, which it doesn't have).
func LockWithdrawal(ctx context.Context, q *db.Queries, id uuid.UUID) (db.WithdrawalCase, error) {
	if _, err := q.GetCaseForUpdate(ctx, id); err != nil {
		return db.WithdrawalCase{}, err
	}
	return q.GetWithdrawal(ctx, id)
}

func NotFound(id uuid.UUID) error {
	return domain.NotFound(domain.Problem{
		Field: "withdrawal_id", Code: "withdrawal_not_found", Message: fmt.Sprintf("No withdrawal %s.", id),
	})
}
