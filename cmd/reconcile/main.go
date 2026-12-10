// Command reconcile flags payouts the provider has gone quiet on: `reconcile`. Run it on a
// schedule (cron locally, EventBridge on AWS); re-running is always safe.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/actions"
	"payoutreview/internal/config"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/processor"
	"payoutreview/internal/reconcile"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx := context.Background()
	pool, err := store.NewPool(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		slog.Error("connect", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	traceID := uuid.New() // One trace ID per run, on every audit event it writes.
	var found int
	var watched processor.Watched
	err = store.InTx(ctx, pool, func(q *db.Queries) error {
		active, err := rules.ActivePolicy(ctx, q, "withdrawal", investigation.BuiltInPolicy())
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if found, err = reconcile.Run(ctx, q, now, active.Checks, traceID); err != nil {
			return err
		}
		// Payments a processor has gone quiet on become missing-event or outage cases.
		env := processor.Env{
			Q: q, Now: now, Actor: lifecycle.Actor{ID: domain.ActorReconciler, TraceID: traceID},
			Policy:   func(context.Context) (investigation.Policy, error) { return active.Checks, nil },
			Narrator: investigation.TemplateNarrator{},
		}
		watched, err = env.Watch(ctx, active.Checks)
		return err
	})
	if err != nil {
		slog.Error("reconcile failed", "trace_id", traceID, "error", err)
		os.Exit(1)
	}
	// Every applied account action, against the operator's admin (step 7), chosen exactly as the
	// API chooses it, so a pilot never compares its accounts with the simulator.
	partners, err := config.PartnersFromEnv()
	if err != nil {
		slog.Error("partner settings", "error", err)
		os.Exit(1)
	}
	admin, _, err := actions.NewAdmin(partners.OperatorAdmin, partners.OperatorAdminURL, partners.OperatorAdminToken, pool)
	if err != nil {
		slog.Error("partner settings", "error", err)
		os.Exit(1)
	}
	accounts, err := actions.Reconcile(ctx, pool, admin, time.Now().UTC())
	if err != nil {
		slog.Error("account reconcile failed", "trace_id", traceID, "error", err)
		os.Exit(1)
	}
	slog.Info("reconcile finished", "trace_id", traceID, "new_findings", found,
		"missing_event_cases", watched.MissingEvents, "outage_cases", watched.Outages,
		"accounts_checked", accounts.Accounts, "account_findings", accounts.Findings, "accounts_unreadable", accounts.Unreadable)
}
