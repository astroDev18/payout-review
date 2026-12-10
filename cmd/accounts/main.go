// Command accounts creates a pilot's first ops admin, who then adds everyone else in the app.
// The password is read from stdin, so it never appears in a shell history or a process list:
//
//	fly ssh console -C "accounts first-admin jane.doe" < password.txt
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/accounts"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 3 || os.Args[1] != "first-admin" {
		return fmt.Errorf("usage: accounts first-admin <user-id>  (password on stdin)")
	}
	password, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && password == "" {
		return fmt.Errorf("read the password from stdin: %w", err)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	userID := strings.TrimSpace(os.Args[2])
	err = store.InTx(ctx, pool, func(q *db.Queries) error {
		// Only when no admin can sign in yet: after that, admins are added in the app.
		existing, err := q.StaffAccounts(ctx)
		if err != nil {
			return err
		}
		for _, a := range existing {
			if a.Role == domain.RoleOpsAdmin && a.HasCredentials && !a.DisabledAt.Valid {
				return fmt.Errorf("%s can already sign in as an admin: add accounts in the app", a.ID)
			}
		}
		env := accounts.Env{Q: q, Now: time.Now().UTC(), Actor: userID}
		return env.Create(ctx, accounts.NewAccount{UserID: userID, Role: domain.RoleOpsAdmin, Password: strings.TrimRight(password, "\r\n")})
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s created. Sign in at /app/ to enrol an authenticator app.\n", userID)
	return nil
}
