// Command devtoken stands in for the identity service locally: `devtoken reviewer-1`.
// It prints a one-hour token for a user that exists in the database.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: devtoken <user-id>   (see tools/synthetic for the seeded users)")
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := store.NewPool(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer pool.Close()
	user, err := db.New(pool).GetUser(ctx, os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "unknown user %q: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	token, err := auth.IssueToken(
		[]byte(os.Getenv("TOKEN_SECRET")),
		user.ID,
		user.Role,
		time.Hour,
		time.Now(),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(token)
}
