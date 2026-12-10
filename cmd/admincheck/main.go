// Command admincheck tests an operator's admin bridge before write-backs are switched on:
//
//	OPERATOR_ADMIN_TOKEN=... admincheck -url https://admin-sandbox.operator.example/payout-review -account sandbox-cust-1
//
// It restricts and then unrestricts the named account, so use a sandbox account that starts
// active. Each guarantee the write-back worker relies on is a step; it stops at the first that
// fails and exits 1. The token comes from the environment, never a flag, so it stays out of
// shell history.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"payoutreview/internal/actions"
)

func main() {
	baseURL := flag.String("url", "", "the bridge's base URL (its /changes and /accounts/{id} are called)")
	account := flag.String("account", "", "a sandbox account that starts active: it is restricted, then unrestricted")
	flag.Parse()
	token := os.Getenv("OPERATOR_ADMIN_TOKEN")
	if *baseURL == "" || *account == "" || token == "" {
		fmt.Fprintln(os.Stderr, "usage: OPERATOR_ADMIN_TOKEN=... admincheck -url <bridge base URL> -account <sandbox account>")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin := &actions.HTTPAdmin{BaseURL: *baseURL, Token: token}
	fmt.Printf("Checking %s with account %s\n", admin.Name(), *account)
	failed := false
	for _, step := range actions.CheckAdmin(ctx, admin, *account) {
		mark := "ok  "
		if !step.OK {
			mark, failed = "FAIL", true
		}
		fmt.Printf("  %s %s", mark, step.Step)
		if step.Detail != "" {
			fmt.Printf(": %s", step.Detail)
		}
		fmt.Println()
	}
	if failed {
		fmt.Println("The bridge isn't ready: keep OPERATOR_ADMIN=manual until every step passes.")
		os.Exit(1)
	}
	fmt.Println("Every step passed: the bridge can take write-backs (OPERATOR_ADMIN=http).")
}
