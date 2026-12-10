package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// AppRole is the restricted role from migration 00004: no UPDATE, DELETE or TRUNCATE on history.
const AppRole = "payout_review_app"

// EnsureAppLogin creates (or updates) the login the API and jobs connect as: a member of AppRole
// with no other powers. owner is the migrating connection; it refuses to demote itself.
func EnsureAppLogin(ctx context.Context, owner *sql.DB, user, password string) error {
	if user == "" || password == "" {
		return fmt.Errorf("app login needs both a user and a password")
	}
	var current string
	if err := owner.QueryRowContext(ctx, `SELECT current_user`).Scan(&current); err != nil {
		return err
	}
	if user == current {
		return fmt.Errorf("the app login %q is the schema owner; use a separate user", user)
	}
	name := pgx.Identifier{user}.Sanitize()
	// DDL can't take bind parameters; standard_conforming_strings makes doubling quotes enough.
	literal := "'" + strings.ReplaceAll(password, "'", "''") + "'"
	statements := []string{
		// Several test binaries may race to create it; the loser just carries on.
		`DO $$ BEGIN CREATE ROLE ` + name + ` LOGIN; EXCEPTION WHEN duplicate_object THEN NULL; END $$`,
		`ALTER ROLE ` + name + ` WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS PASSWORD ` + literal,
		`GRANT ` + AppRole + ` TO ` + name,
	}
	for _, statement := range statements {
		if _, err := owner.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("set up app login %s: %w", user, err)
		}
	}
	return nil
}
