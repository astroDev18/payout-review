// Command api serves the payout review API: `api`. Configure it with DATABASE_URL,
// TOKEN_SECRET, PROVIDER_WEBHOOK_SECRET and optionally ADDR (default :8000).
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"payoutreview/api"
	"payoutreview/internal/actions"
	"payoutreview/internal/agent"
	"payoutreview/internal/alerting"
	"payoutreview/internal/alerts"
	"payoutreview/internal/auditlog"
	"payoutreview/internal/backtest"
	"payoutreview/internal/config"
	"payoutreview/internal/demo"
	"payoutreview/internal/documents"
	"payoutreview/internal/httpapi"
	"payoutreview/internal/investigation"
	"payoutreview/internal/processor"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
	"payoutreview/internal/trades"
	"payoutreview/internal/webui"
	"payoutreview/internal/worker"
)

func main() {
	// Errors are also posted to ERROR_WEBHOOK_URL (Slack or a pager), when it is set.
	slog.SetDefault(slog.New(alerting.New(slog.NewJSONHandler(os.Stdout, nil), os.Getenv("ERROR_WEBHOOK_URL"), "payout-review")))
	if err := run(); err != nil {
		slog.Error("api stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := store.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Every time the app writes comes from the database's clock, re-measured every minute.
	clock := &store.DBClock{}
	if err := clock.Sync(ctx, pool); err != nil {
		return fmt.Errorf("read the database clock: %w", err)
	}
	// The background loops: each finishes its pass in flight when the process is asked to stop.
	var workers worker.Group
	workers.Go(ctx, "clock", time.Minute, nil, func(ctx context.Context) error { return clock.Sync(ctx, pool) })

	// SOP mapping asks Claude when a key is configured; the keyword matcher stands in otherwise,
	// and whenever the model fails, so a manual publish never waits on it.
	var suggester rules.Suggester = rules.KeywordSuggester{}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		suggester = rules.NewClaudeSuggester(key)
	}
	// Unknown processor statuses get a drafted summary only when a key is configured (Claude
	// directly first, else through OpenRouter); the evidence panel needs no model.
	var summarizer processor.Summarizer
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		summarizer = processor.NewClaudeSummarizer(key)
	} else if key := os.Getenv("OPENROUTER_API_KEY"); key != "" {
		summarizer = processor.NewOpenRouterSummarizer(key, os.Getenv("OPENROUTER_MODEL"))
	}
	// The operator's admin system: the admin simulator in the demo; manual mode, where a
	// person applies each approved action; or the operator's admin bridge over HTTPS.
	admin, adminSim, err := actions.NewAdmin(cfg.OperatorAdmin, cfg.OperatorAdminURL, cfg.OperatorAdminToken, pool)
	if err != nil {
		return err
	}
	writeBacks := actions.NewRunner(pool, admin)
	workers.Go(ctx, "write-backs", 5*time.Second, writeBacks.Kicked(), func(ctx context.Context) error {
		done, err := actions.Deliver(ctx, pool, admin, clock.Now())
		if err == nil && done != (actions.Delivered{}) {
			slog.Info("write-backs delivered", "applied", done.Applied, "retrying", done.Retrying, "failed", done.Failed)
		}
		return err
	})

	// Documents: the operator's KYC vendor and helpdesk, simulated in the demo. "off" leaves each
	// nil: document requests and sends are refused with a reason, and no document worker runs.
	// Viewing links are signed with the token secret and served by the demo.
	var kyc documents.KYCVendor
	var kycSim *documents.VendorSimulator
	if cfg.KYCVendor == "simulator" {
		kycSim = &documents.VendorSimulator{Pool: pool, LinkBase: "/demo/kyc/files", LinkSecret: cfg.TokenSecret}
		kyc = kycSim
	}
	var helpdesk documents.Helpdesk
	var helpdeskSim *documents.HelpdeskSimulator
	if cfg.Helpdesk == "simulator" {
		helpdeskSim = &documents.HelpdeskSimulator{Pool: pool}
		helpdesk = helpdeskSim
	}
	var documentWorker *documents.Runner
	if kyc != nil {
		documentWorker = documents.NewRunner(pool, kyc)
		workers.Go(ctx, "documents", 5*time.Second, documentWorker.Kicked(), func(ctx context.Context) error {
			done, err := documents.Sync(ctx, pool, kyc, clock.Now())
			if err == nil && done != (documents.Synced{}) {
				// Counts only: never a document reference or result in the logs.
				slog.Info("documents synced", "created", done.Created, "unreachable", done.Unreachable,
					"received", done.Received, "reminders", done.Reminders, "expired", done.Expired)
			}
			return err
		})
	}
	slog.Info("partners", "operator_admin", admin.Name(), "kyc_vendor", cfg.KYCVendor, "helpdesk", cfg.Helpdesk)

	// Slack intake. The demo reads a simulated workspace: its console signs messages with the
	// provider secret, and outcomes are "posted" to an in-memory Slack. A real workspace needs
	// SLACK_SIGNING_SECRETS and SLACK_CHANNELS; outcomes go back only with SLACK_BOT_TOKEN.
	slackSecrets, channels := cfg.SlackSecrets, []alerts.Channel(nil)
	if cfg.SlackChannels != "" {
		if channels, err = alerts.ParseChannels(cfg.SlackChannels); err != nil {
			return err
		}
	}
	var poster alerts.Poster
	var slackSim *alerts.Simulator
	switch {
	case len(slackSecrets) > 0 && cfg.SlackBotToken != "":
		poster = alerts.SlackAPI{Token: cfg.SlackBotToken}
	case len(slackSecrets) == 0 && cfg.DemoMode:
		slackSecrets, channels = [][]byte{cfg.ProviderWebhookSecret}, alerts.DemoChannels
		slackSim = &alerts.Simulator{}
		poster = slackSim
	}
	if poster != nil {
		// Closed Slack alerts' outcomes go back to their threads, retried with backoff.
		workers.Go(ctx, "slack-outcomes", 5*time.Second, nil, func(ctx context.Context) error {
			sent, failed, err := alerts.Deliver(ctx, pool, poster, clock.Now())
			if err == nil && sent+failed > 0 {
				slog.Info("slack outcomes", "sent", sent, "failed", failed)
			}
			return err
		})
		// Trade review escalations reach their ops owner through the same Slack adapter. Without
		// Slack configured they wait, shown as unsent on the case.
		workers.Go(ctx, "trade-escalations", 5*time.Second, nil, func(ctx context.Context) error {
			done, err := trades.Deliver(ctx, pool, poster, clock.Now())
			if err == nil && done.Sent+done.Failed > 0 {
				slog.Info("trade escalations", "sent", done.Sent, "failed", done.Failed)
			}
			return err
		})
	}

	// The agent worker (step 10). Claude when a key is configured; in the demo without one, a
	// simulated model, labelled as such everywhere it shows; otherwise none (template summaries).
	var model agent.Model
	switch {
	case os.Getenv("ANTHROPIC_API_KEY") != "":
		model = agent.NewClaude(os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("AGENT_MODEL"))
	case cfg.DemoMode:
		model = agent.Simulated{}
	}
	budgetUSD := int64(50)
	if v := os.Getenv("AGENT_MONTHLY_BUDGET_USD"); v != "" {
		if budgetUSD, err = strconv.ParseInt(v, 10, 64); err != nil || budgetUSD < 0 {
			return fmt.Errorf("AGENT_MONTHLY_BUDGET_USD %q: a whole number of dollars", v)
		}
	}
	agentRunner := agent.NewRunner(pool, model, budgetUSD*1_000_000)
	agentRunner.Now = clock.Now
	workers.Go(ctx, "agent", 5*time.Second, agentRunner.Kicked(), func(ctx context.Context) error {
		n, err := agentRunner.RunPending(ctx, 10)
		if err == nil && n > 0 {
			slog.Info("agent ran", "cases", n) // Counts only: never a case's evidence in the logs.
		}
		return err
	})

	// The audit history, hash-chained, to write-once storage (AUDIT_EXPORT_DIR). auditcheck
	// verifies it against the live table, e.g. after a restore.
	if dir := os.Getenv("AUDIT_EXPORT_DIR"); dir != "" {
		sink := auditlog.FileSink{Dir: dir}
		workers.Go(ctx, "audit-export", time.Minute, nil, func(ctx context.Context) error {
			out, err := auditlog.Export(ctx, pool, sink, clock.Now())
			if err == nil && out.Events > 0 {
				slog.Info("audit exported", "segment", out.Segment, "events", out.Events)
			}
			return err
		})
	}

	server := httpapi.New(httpapi.Options{
		Pool:           pool,
		DemoSignIn:     cfg.DemoMode,
		TokenSecret:    cfg.TokenSecret,
		ProviderSecret: cfg.ProviderWebhookSecret,
		Clock:          clock.Now,
		Policy:         investigation.BuiltInPolicy(),
		Narrator:       investigation.TemplateNarrator{},
		Suggester:      suggester,
		OpenAPI:        api.OpenAPI,
		ProcessorKeys:  cfg.ProcessorKeys,
		Summarizer:     summarizer,
		Admin:          admin,
		WriteBacks:     writeBacks,
		AlertSecrets:   cfg.AlertKeys,
		SlackSecrets:   slackSecrets,
		SlackChannels:  channels,
		Vendor:         kyc,
		Helpdesk:       helpdesk,
		DocumentWorker: documentWorker,
		TradeChannel:   os.Getenv("TRADE_ESCALATION_CHANNEL"),
		Agent:          agentRunner,
		WorkerHealth:   workers.Health,
	})
	handler := withWorkerHealth(withUI(server.Handler()), &workers, clock.Now)
	defer func() {
		if !workers.Wait(30 * time.Second) {
			slog.Warn("a worker pass was still running at shutdown")
		}
	}()
	if cfg.DemoMode {
		if err := demo.SeedCast(ctx, pool); err != nil {
			return err
		}
		// A written procedure beside every reason, unless one is already published.
		if seeded, err := demo.SeedProcedures(ctx, pool); err != nil {
			return err
		} else if seeded > 0 {
			slog.Info("demo procedures published", "reasons", seeded)
		}
		// The backtest's sample customers, in the background so startup isn't held up.
		go func() {
			seeded, err := backtest.SeedSample(ctx, pool, "platform-wallet")
			if err != nil {
				slog.Error("seed backtest sample", "error", err)
				return
			}
			slog.Info("backtest sample ready", "customers_added", seeded)
		}()
		handler = withDemo(handler, demo.Options{
			Pool: pool, TokenSecret: cfg.TokenSecret, ProviderSecret: cfg.ProviderWebhookSecret,
			API: handler, GeneratorURL: cfg.DemoGeneratorURL, ProcessorKeys: cfg.ProcessorKeys, AdminSim: adminSim,
			Slack: slackSim, SlackSecret: cfg.ProviderWebhookSecret, AlertKeys: cfg.AlertKeys,
			KYC: kycSim, Helpdesk: helpdeskSim, Documents: documentWorker,
		})
	}
	// The hosted demo's password gate: the app and the console ask for it; the API needs a token anyway.
	if password := os.Getenv("DEMO_PASSWORD"); password != "" {
		handler = withPasswordGate(handler, password)
	}
	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown) // Let in-flight transactions finish before exiting.
	}()
	slog.Info("listening", "addr", cfg.Addr)
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// withWorkerHealth serves /health/workers for the uptime monitor: 503 when a background loop
// hasn't had a good pass for too long. Fly's own check stays on /health, so an outside system
// being down never restarts the app.
func withWorkerHealth(next http.Handler, workers *worker.Group, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/workers", func(w http.ResponseWriter, _ *http.Request) {
		status := workers.Health(now())
		code := http.StatusOK
		for _, s := range status {
			if s.Stale {
				code = http.StatusServiceUnavailable
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"workers": status})
	})
	mux.Handle("/", next)
	return mux
}

// withUI serves the product UI at /app/ in front of the API.
func withUI(api http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/app/", webui.Handler())
	mux.Handle("GET /app", http.RedirectHandler("/app/", http.StatusMovedPermanently))
	mux.Handle("GET /{$}", webui.Landing()) // The bare host is the public landing page.
	mux.Handle("/", api)
	return mux
}

// withDemo adds the /demo/ console in front of the API. Everything else goes to the API untouched.
func withDemo(api http.Handler, options demo.Options) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/demo/", demo.Handler(options))
	mux.Handle("/", api)
	return mux
}

// withPasswordGate asks for the demo password (any user name) before the app and the console.
// Health checks and the API itself pass: the API refuses anyone without a token regardless.
func withPasswordGate(next http.Handler, password string) http.Handler {
	want := sha256.Sum256([]byte(password))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gated := r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/app") || strings.HasPrefix(r.URL.Path, "/demo")
		if gated {
			_, given, ok := r.BasicAuth()
			got := sha256.Sum256([]byte(given))
			if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Payout Review demo", charset="UTF-8"`)
				http.Error(w, "This demo needs its password.", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
