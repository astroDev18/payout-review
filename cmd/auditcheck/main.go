// Command auditcheck verifies the exported audit history against the live table: `auditcheck`.
// Run it after a restore from backup, or on a schedule. It reads DATABASE_URL and
// AUDIT_EXPORT_DIR, and exits 1 on any edit, deletion, gap or broken chain.
package main

import (
	"context"
	"fmt"
	"os"

	"payoutreview/internal/auditlog"
	"payoutreview/internal/store"
)

func main() {
	dir := os.Getenv("AUDIT_EXPORT_DIR")
	if dir == "" || os.Getenv("DATABASE_URL") == "" {
		fmt.Fprintln(os.Stderr, "set DATABASE_URL and AUDIT_EXPORT_DIR")
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := store.NewPool(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer pool.Close()
	report, err := auditlog.Verify(ctx, pool, auditlog.FileSink{Dir: dir})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fmt.Printf("%d segments, %d events verified\n", report.Segments, report.Events)
	for _, p := range report.Problems {
		fmt.Println("PROBLEM:", p)
	}
	if len(report.Problems) > 0 {
		os.Exit(1)
	}
	fmt.Println("The audit history matches its write-once copy.")
}
