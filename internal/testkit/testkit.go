// Package testkit gives each test a fresh PostgreSQL database cloned from a migrated
// template, a running API, and small builders for upstream data.
package testkit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	dbfiles "payoutreview/db"
	"payoutreview/internal/actions"
	"payoutreview/internal/agent"
	"payoutreview/internal/alerts"
	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/documents"
	"payoutreview/internal/domain"
	"payoutreview/internal/httpapi"
	"payoutreview/internal/investigation"
	"payoutreview/internal/processor"
	"payoutreview/internal/provider"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
	"payoutreview/internal/trades"
)

var (
	TokenSecret    = []byte("test-only-token-secret-that-is-long-enough")
	ProviderSecret = []byte("test-only-provider-secret-that-is-long-enough")
	// Now is the pinned clock for every test.
	Now = time.Date(2026, 11, 25, 15, 0, 0, 0, time.UTC)
)

// templateName is per test binary: go test runs packages in parallel, and two packages sharing
// one template would race to drop and re-create it.
var templateName = "payout_review_tpl_" + strings.Map(func(r rune) rune {
	if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return r
	}
	return '_'
}, strings.ToLower(filepath.Base(os.Args[0])))

// serverURL is the PostgreSQL server to create test databases on, without a database name.
func serverURL() string {
	if url := os.Getenv("TEST_DATABASE_URL"); url != "" {
		return url
	}
	return "postgres://127.0.0.1:5432" // Not "localhost": IPv6 resolution adds ~0.4s per connection on macOS.
}

// The API under test connects as the restricted app login, as in production, so a missing grant
// fails a test; setup and attacks use the owner connection (Env.Pool).
const (
	appUser     = "payout_review_test_app"
	appPassword = "test-only-app-password"
)

func appDatabaseURL(name string) string {
	parsed, err := url.Parse(databaseURL(name))
	if err != nil {
		panic(err) // serverURL is ours; a bad one is a broken test setup.
	}
	parsed.User = url.UserPassword(appUser, appPassword)
	return parsed.String()
}

func databaseURL(name string) string {
	return strings.TrimRight(serverURL(), "/") + "/" + name + "?sslmode=disable"
}

var templateOnce sync.Once
var templateErr error

// template migrates a template database once per test binary; each test clones it.
func template(ctx context.Context) error {
	templateOnce.Do(func() {
		admin, err := pgx.Connect(ctx, databaseURL("postgres"))
		if err != nil {
			templateErr = err
			return
		}
		defer admin.Close(ctx)
		_, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+templateName+` WITH (FORCE)`)
		if _, templateErr = admin.Exec(ctx, `CREATE DATABASE `+templateName); templateErr != nil {
			return
		}
		conn, err := sql.Open("pgx", databaseURL(templateName))
		if err != nil {
			templateErr = err
			return
		}
		defer conn.Close() // A template must have no open connections to be cloned.
		goose.SetBaseFS(dbfiles.Migrations)
		goose.SetLogger(goose.NopLogger())
		if templateErr = goose.SetDialect("postgres"); templateErr == nil {
			templateErr = goose.Up(conn, "migrations")
		}
		if templateErr == nil {
			templateErr = store.EnsureAppLogin(ctx, conn, appUser, appPassword)
		}
	})
	return templateErr
}

// Env is one test's world: its own database and API server.
type Env struct {
	T        *testing.T
	Pool     *pgxpool.Pool // The schema owner: for setup and for attacking the guards.
	AppPool  *pgxpool.Pool // The restricted app login the API uses.
	Server   *httptest.Server
	Clock    *Clock
	AdminSim *actions.AdminSimulator // The simulated operator admin, unless a test swapped in another.
	Admin    actions.OperatorAdmin
	// The simulated KYC vendor and helpdesk. Tests run the document worker with SyncDocuments.
	KYC      *documents.VendorSimulator
	Helpdesk *documents.HelpdeskSimulator
	// The agent worker, on the simulated model with a generous budget. Tests swap the model to
	// play one that misbehaves, and run it with RunAgent.
	Agent *agent.Runner
}

type Clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Clock) Advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
}

type Options struct {
	Policy        *investigation.Policy
	Narrator      investigation.Narrator
	Suggester     rules.Suggester
	ProcessorKeys map[string][][]byte
	Summarizer    processor.Summarizer
	Admin         actions.OperatorAdmin // The operator's admin; the admin simulator otherwise.
	// NoDocuments runs with no KYC vendor or helpdesk connected, as a pilot does before its own.
	NoDocuments bool
}

func New(t *testing.T, options ...Options) *Env {
	t.Helper()
	if !testing.Verbose() {
		slog.SetDefault(slog.New(slog.DiscardHandler)) // Server logs only with -v.
	}
	ctx := context.Background()
	if err := template(ctx); err != nil {
		t.Fatalf("prepare template database (is PostgreSQL running at %s?): %v", serverURL(), err)
	}
	name := "payout_review_test_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	admin, err := pgx.Connect(ctx, databaseURL("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, name, templateName)); err != nil {
		t.Fatal(err)
	}
	admin.Close(ctx)

	pool, err := store.NewPool(ctx, databaseURL(name))
	if err != nil {
		t.Fatal(err)
	}
	appPool, err := store.NewPool(ctx, appDatabaseURL(name))
	if err != nil {
		t.Fatal(err)
	}
	policy := investigation.BuiltInPolicy()
	var narrator investigation.Narrator = investigation.TemplateNarrator{}
	var suggester rules.Suggester
	var processorKeys map[string][][]byte
	var summarizer processor.Summarizer
	clock := &Clock{now: Now}
	adminSim := &actions.AdminSimulator{Pool: appPool, Now: clock.Now}
	kyc := &documents.VendorSimulator{Pool: appPool, Now: clock.Now, LinkBase: "/demo/kyc/files", LinkSecret: TokenSecret}
	helpdesk := &documents.HelpdeskSimulator{Pool: appPool, Now: clock.Now}
	agentRunner := agent.NewRunner(appPool, agent.Simulated{}, 1_000_000_000)
	agentRunner.Now = clock.Now
	var operatorAdmin actions.OperatorAdmin = adminSim
	var vendor documents.KYCVendor = kyc
	var desk documents.Helpdesk = helpdesk
	for _, option := range options {
		if option.NoDocuments {
			vendor, desk = nil, nil
		}
		if option.Admin != nil {
			operatorAdmin = option.Admin
		}
		if option.ProcessorKeys != nil {
			processorKeys = option.ProcessorKeys
		}
		if option.Summarizer != nil {
			summarizer = option.Summarizer
		}
		if option.Suggester != nil {
			suggester = option.Suggester
		}
		if option.Policy != nil {
			policy = *option.Policy
		}
		if option.Narrator != nil {
			narrator = option.Narrator
		}
	}
	server := httptest.NewServer(httpapi.New(httpapi.Options{
		Pool: appPool, TokenSecret: TokenSecret, ProviderSecret: ProviderSecret,
		Clock: clock.Now, Policy: policy, Narrator: narrator, Suggester: suggester,
		OpenAPI: []byte("openapi: 3.1.0\n"), ProcessorKeys: processorKeys, Summarizer: summarizer,
		Admin: operatorAdmin, // No worker: tests deliver write-backs themselves, with DeliverWriteBacks.
		// Alerts are signed with ProviderSecret; Slack reads the demo channel, signed with it too.
		SlackSecrets: [][]byte{ProviderSecret}, SlackChannels: alerts.DemoChannels,
		Vendor: vendor, Helpdesk: desk, // No document worker: tests run passes with SyncDocuments.
		Agent: agentRunner,
	}).Handler())

	env := &Env{T: t, Pool: pool, AppPool: appPool, Server: server, Clock: clock, AdminSim: adminSim, Admin: operatorAdmin, KYC: kyc, Helpdesk: helpdesk, Agent: agentRunner}
	t.Cleanup(func() {
		server.Close()
		appPool.Close()
		pool.Close()
		admin, err := pgx.Connect(context.Background(), databaseURL("postgres"))
		if err == nil {
			_, _ = admin.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE %s WITH (FORCE)`, name))
			admin.Close(context.Background())
		}
	})
	env.seedStaff()
	return env
}

// Staff users every test can act as.
const (
	Platform   = "platform-wallet"
	Reviewer   = "reviewer-1"
	Reviewer2  = "reviewer-2"
	OpsAdmin   = "ops-admin"
	Compliance = "compliance-analyst"
	Support    = "support-agent"
)

func (e *Env) seedStaff() {
	e.Exec(`INSERT INTO users (id, role) VALUES
		('platform-wallet', 'platform'), ('reviewer-1', 'reviewer'), ('reviewer-2', 'reviewer'),
		('ops-admin', 'ops_admin'), ('compliance-analyst', 'finance_compliance'),
		('support-agent', 'support')`)
}

// Exec runs SQL directly, for setting up upstream data or attacking the guards.
func (e *Env) Exec(sql string, args ...any) {
	e.T.Helper()
	if _, err := e.Pool.Exec(context.Background(), sql, args...); err != nil {
		e.T.Fatalf("exec %q: %v", sql, err)
	}
}

// TryExec runs SQL and returns the error, for asserting the database refuses it.
func (e *Env) TryExec(sql string, args ...any) error {
	_, err := e.Pool.Exec(context.Background(), sql, args...)
	return err
}

// TryExecAsApp runs SQL as the API's restricted login, to prove what the role itself refuses.
func (e *Env) TryExecAsApp(sql string, args ...any) error {
	_, err := e.AppPool.Exec(context.Background(), sql, args...)
	return err
}

func (e *Env) Scalar(sql string, args ...any) any {
	e.T.Helper()
	var value any
	if err := e.Pool.QueryRow(context.Background(), sql, args...).Scan(&value); err != nil {
		e.T.Fatalf("query %q: %v", sql, err)
	}
	return value
}

func (e *Env) Token(userID string) string {
	e.T.Helper()
	var role domain.Role
	if err := e.Pool.QueryRow(context.Background(), `SELECT role FROM users WHERE id = $1`, userID).Scan(&role); err != nil {
		e.T.Fatalf("no user %s: %v", userID, err)
	}
	token, err := auth.IssueToken(TokenSecret, userID, role, time.Hour, e.Clock.Now())
	if err != nil {
		e.T.Fatal(err)
	}
	return token
}

type Response struct {
	Status int
	Body   []byte
	Header http.Header
}

func (r Response) JSON(t *testing.T) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return body
}

func (r Response) List(t *testing.T) []map[string]any {
	t.Helper()
	var body []map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
	return body
}

// ErrorCodes lists the codes of an error response, for asserting on why a call was refused.
func (r Response) ErrorCodes(t *testing.T) []string {
	t.Helper()
	var body struct {
		Errors []domain.Problem `json:"errors"`
	}
	_ = json.Unmarshal(r.Body, &body)
	codes := []string{}
	for _, problem := range body.Errors {
		codes = append(codes, problem.Code)
	}
	return codes
}

// Call makes a request as userID; pass "" to call without a token.
func (e *Env) Call(userID, method, path string, body any, headers ...string) Response {
	e.T.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			e.T.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, e.Server.URL+path, reader)
	if err != nil {
		e.T.Fatal(err)
	}
	if userID != "" {
		request.Header.Set("Authorization", "Bearer "+e.Token(userID))
	}
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	return e.do(request)
}

// ProviderCallback sends a correctly signed provider event.
func (e *Env) ProviderCallback(event map[string]any) Response {
	e.T.Helper()
	body, _ := json.Marshal(event)
	return e.SignedCallback(body, provider.Sign(ProviderSecret, body))
}

// ProcessorEvent sends item as adapter's webhook, built and signed the way that processor does.
func (e *Env) ProcessorEvent(adapter string, item processor.Item) Response {
	e.T.Helper()
	return e.ProcessorEventSigned(adapter, item, ProviderSecret, e.Clock.Now())
}

// ProcessorEventSigned is ProcessorEvent with a chosen key and signing time.
func (e *Env) ProcessorEventSigned(adapter string, item processor.Item, key []byte, at time.Time) Response {
	e.T.Helper()
	a, err := processor.Lookup(adapter)
	if err != nil {
		e.T.Fatal(err)
	}
	body, header, err := a.Build(item, key, at)
	if err != nil {
		e.T.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, e.Server.URL+"/processors/"+adapter+"/events", bytes.NewReader(body))
	if err != nil {
		e.T.Fatal(err)
	}
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return e.do(request)
}

func (e *Env) SignedCallback(body []byte, signature string) Response {
	e.T.Helper()
	request, err := http.NewRequest(http.MethodPost, e.Server.URL+"/provider/events", bytes.NewReader(body))
	if err != nil {
		e.T.Fatal(err)
	}
	request.Header.Set(provider.SignatureHeader, signature)
	return e.do(request)
}

func (e *Env) do(request *http.Request) Response {
	e.T.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		e.T.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		e.T.Fatal(err)
	}
	return Response{Status: response.StatusCode, Body: body, Header: response.Header}
}

// Upload posts a multipart form as userID, one part per entry, in the order given.
func (e *Env) Upload(userID, path string, parts ...Part) Response {
	e.T.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		w, err := writer.CreateFormFile(part.Name, part.Name+".csv")
		if err != nil {
			e.T.Fatal(err)
		}
		if _, err := w.Write(part.Body); err != nil {
			e.T.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		e.T.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, e.Server.URL+path, &body)
	if err != nil {
		e.T.Fatal(err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if userID != "" {
		request.Header.Set("Authorization", "Bearer "+e.Token(userID))
	}
	return e.do(request)
}

// Part is one part of a multipart upload.
type Part struct {
	Name string
	Body []byte
}

// DeliverWriteBacks runs one write-back pass as the API's worker would, after approvals commit.
// Alert sends one alert to POST /alerts, signed with ProviderSecret at the test clock.
func (e *Env) Alert(alert map[string]any) Response {
	e.T.Helper()
	body, err := json.Marshal(alert)
	if err != nil {
		e.T.Fatal(err)
	}
	return e.AlertSigned(body, alerts.Sign(ProviderSecret, body, e.Clock.Now()))
}

// AlertSigned sends a raw body with the given X-Alert-Signature; empty sends none.
func (e *Env) AlertSigned(body []byte, signature string) Response {
	e.T.Helper()
	request, err := http.NewRequest(http.MethodPost, e.Server.URL+"/alerts", bytes.NewReader(body))
	if err != nil {
		e.T.Fatal(err)
	}
	if signature != "" {
		request.Header.Set(alerts.SignatureHeader, signature)
	}
	return e.do(request)
}

// Slack sends one Events API event from the demo channel, signed as Slack signs.
func (e *Env) Slack(event alerts.SlackMessage) Response {
	e.T.Helper()
	if event.Channel == "" {
		event.Channel = alerts.DemoChannels[0].ID
	}
	if event.Type == "" {
		event.Type = "message"
	}
	body, err := json.Marshal(alerts.SlackEnvelope{Type: "event_callback", EventID: "Ev" + event.TS, Event: event})
	if err != nil {
		e.T.Fatal(err)
	}
	timestamp, signature := alerts.SignSlack(ProviderSecret, body, e.Clock.Now())
	request, err := http.NewRequest(http.MethodPost, e.Server.URL+"/slack/events", bytes.NewReader(body))
	if err != nil {
		e.T.Fatal(err)
	}
	request.Header.Set("X-Slack-Request-Timestamp", timestamp)
	request.Header.Set("X-Slack-Signature", signature)
	return e.do(request)
}

// DeliverSlack posts due outcomes to a simulated Slack.
func (e *Env) DeliverSlack(slack *alerts.Simulator) (sent, failed int) {
	e.T.Helper()
	sent, failed, err := alerts.Deliver(context.Background(), e.AppPool, slack, e.Clock.Now())
	if err != nil {
		e.T.Fatal(err)
	}
	return sent, failed
}

func (e *Env) DeliverWriteBacks() actions.Delivered {
	e.T.Helper()
	done, err := actions.Deliver(context.Background(), e.AppPool, e.Admin, e.Clock.Now())
	if err != nil {
		e.T.Fatalf("deliver write-backs: %v", err)
	}
	return done
}

// ReconcileAccounts runs the hourly account reconcile now.
func (e *Env) ReconcileAccounts() actions.Reconciled {
	e.T.Helper()
	done, err := actions.Reconcile(context.Background(), e.AppPool, e.Admin, e.Clock.Now())
	if err != nil {
		e.T.Fatalf("reconcile accounts: %v", err)
	}
	return done
}

// SyncDocuments runs one pass of the document worker at the test clock.
func (e *Env) SyncDocuments() documents.Synced {
	e.T.Helper()
	done, err := documents.Sync(context.Background(), e.AppPool, e.KYC, e.Clock.Now())
	if err != nil {
		e.T.Fatalf("document pass: %v", err)
	}
	return done
}

// DeliverTradeEscalations posts due trade review escalation notices to a simulated Slack.
func (e *Env) DeliverTradeEscalations(slack *alerts.Simulator) trades.Notified {
	e.T.Helper()
	done, err := trades.Deliver(context.Background(), e.AppPool, slack, e.Clock.Now())
	if err != nil {
		e.T.Fatalf("trade escalations: %v", err)
	}
	return done
}

// RunAgent runs the agent once on a case, as the worker would.
func (e *Env) RunAgent(caseID string) agent.Outcome {
	e.T.Helper()
	out, err := e.Agent.Run(context.Background(), uuid.MustParse(caseID), domain.ActorAgent)
	if err != nil {
		e.T.Fatalf("agent run: %v", err)
	}
	return out
}

// InTx runs fn in a transaction on the API's own pool, as the app reads.
func (e *Env) InTx(fn func(q *db.Queries) error) error {
	return store.InTx(context.Background(), e.AppPool, fn)
}
