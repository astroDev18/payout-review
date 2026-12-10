package demo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

// Cast is the staff the console and the generator act as. The generator's STAFF list
// (tools/synthetic/synthetic/world.py) must name the same users.
var Cast = []db.InsertStaffUserParams{
	{ID: "platform-wallet", Role: domain.RolePlatform},
	{ID: "reviewer-1", Role: domain.RoleReviewer},
	{ID: "reviewer-2", Role: domain.RoleReviewer},
	{ID: "reviewer-3", Role: domain.RoleReviewer},
	{ID: "ops-admin", Role: domain.RoleOpsAdmin},
	{ID: "compliance-analyst", Role: domain.RoleFinanceCompliance},
	{ID: "support-agent", Role: domain.RoleSupport},
}

// SeedCast adds any missing cast members; existing users are left as they are.
func SeedCast(ctx context.Context, pool *pgxpool.Pool) error {
	q := db.New(pool)
	for _, user := range Cast {
		if err := q.InsertStaffUser(ctx, user); err != nil {
			return fmt.Errorf("seed demo user %s: %w", user.ID, err)
		}
	}
	return nil
}
