// Package httpapi is the HTTP surface. Handlers parse input, call one service inside one
// transaction, and write the result; the rules live in the services and the database.
package httpapi

import (
	"cmp"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/actions"
	"payoutreview/internal/agent"
	"payoutreview/internal/alerts"
	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/documents"
	"payoutreview/internal/investigation"
	"payoutreview/internal/processor"
	"payoutreview/internal/review"
	"payoutreview/internal/rules"
	"payoutreview/internal/store"
	"payoutreview/internal/worker"
)

type Server struct {
	pool           *pgxpool.Pool
	tokenSecret    []byte
	providerSecret []byte
	clock          func() time.Time
	policy         investigation.Policy // The built-in thresholds, in force until ops publishes a version.
	narrator       investigation.Narrator
	suggester      rules.Suggester
	openAPI        []byte
	adapterKeys    map[string][][]byte
	summarizer     processor.Summarizer
	admin          actions.OperatorAdmin           // The operator's admin system; nil in tests that don't write back.
	writeBacks     *actions.Runner                 // Nudged after an approval commits; nil-safe.
	alertSecrets   [][]byte                        // Alert webhook keys, newest first; none means ProviderSecret.
	slackSecrets   [][]byte                        // Slack signing secrets; none means Slack intake is off.
	slackChannels  []alerts.Channel                // The Slack channels read into alerts, with their patterns.
	vendor         documents.KYCVendor             // The operator's KYC vendor; nil means documents can't be viewed.
	workerHealth   func(time.Time) []worker.Status // The background loops' health, for the integrations page.
	helpdesk       documents.Helpdesk              // The operator's helpdesk; nil means messages can't be sent.
	documentWorker *documents.Runner               // Nudged after a new request; nil-safe.
	tradeChannel   string                          // The Slack channel trade escalations are posted to.
	agent          *agent.Runner                   // The agent worker; nil means no suggestions.
	demoSignIn     bool                            // The demo's user switcher mints tokens; else sign-in with MFA.
}

type Options struct {
	Pool           *pgxpool.Pool
	DemoSignIn     bool // The /demo/ console is on: the UI switches users without a password.
	TokenSecret    []byte
	ProviderSecret []byte
	Clock          func() time.Time     // Tests pin "now"; production passes time.Now.
	Policy         investigation.Policy // Built-in thresholds; published versions override them.
	Narrator       investigation.Narrator
	Suggester      rules.Suggester // Maps SOP sections to reason codes; nil means keyword matching.
	OpenAPI        []byte
	// Each processor adapter's signing keys, newest first; an adapter without any uses
	// ProviderSecret. More than one while a key rotates.
	ProcessorKeys map[string][][]byte
	// Drafts summaries of unknown processor statuses; nil means no drafts, only the evidence.
	Summarizer processor.Summarizer
	// The operator's admin (its back office or the simulator), and the worker that writes approved actions
	// back to it. Either may be nil.
	Admin      actions.OperatorAdmin
	WriteBacks *actions.Runner
	// Alert intake: webhook keys (newest first; none means ProviderSecret), and Slack's signing
	// secrets and channels. No Slack secret means POST /slack/events answers 404.
	AlertSecrets  [][]byte
	SlackSecrets  [][]byte
	SlackChannels []alerts.Channel
	// Documents: the KYC vendor and helpdesk adapters (simulators in the demo), and the worker
	// that creates vendor requests, collects results, drafts reminders and expires requests.
	Vendor documents.KYCVendor
	// The background loops' health (the API's worker group), shown on the integrations page.
	WorkerHealth   func(time.Time) []worker.Status
	Helpdesk       documents.Helpdesk
	DocumentWorker *documents.Runner
	// The Slack channel trade review escalations are posted to ("risk-ops" when empty).
	TradeChannel string
	// The agent worker: its model (nil for the template only) and monthly budget.
	Agent *agent.Runner
}

func New(o Options) *Server {
	suggester := o.Suggester
	if suggester == nil {
		suggester = rules.KeywordSuggester{}
	}
	return &Server{
		suggester:      suggester,
		demoSignIn:     o.DemoSignIn,
		pool:           o.Pool,
		tokenSecret:    o.TokenSecret,
		providerSecret: o.ProviderSecret,
		clock:          o.Clock,
		policy:         o.Policy,
		narrator:       o.Narrator,
		openAPI:        o.OpenAPI,
		adapterKeys:    o.ProcessorKeys,
		summarizer:     o.Summarizer,
		admin:          o.Admin,
		writeBacks:     o.WriteBacks,
		alertSecrets:   o.AlertSecrets,
		slackSecrets:   o.SlackSecrets,
		slackChannels:  o.SlackChannels,
		vendor:         o.Vendor,
		workerHealth:   o.WorkerHealth,
		helpdesk:       o.Helpdesk,
		documentWorker: o.DocumentWorker,
		tradeChannel:   cmp.Or(o.TradeChannel, "risk-ops"),
		agent:          o.Agent,
	}
}

func (s *Server) now() time.Time { return s.clock().UTC() }

func (s *Server) inTx(r *http.Request, fn func(q *db.Queries) error) error {
	return store.InTx(r.Context(), s.pool, fn)
}

// route is one pattern ("METHOD /path") and its handler. Every s.allow names the single
// permission the route needs, so this table is the whole access map; read it to audit access.
type route struct {
	pattern string
	handler http.Handler
}

func (s *Server) routes() []route {
	return []route{
		{"GET /health", http.HandlerFunc(s.health)},
		{"GET /openapi.yaml", http.HandlerFunc(s.serveOpenAPI)},

		// Sign-in: public, but every failure counts towards the lock, and the answer never says
		// which part was wrong. Accounts are the operator's admin's.
		{"GET /auth/config", http.HandlerFunc(s.authConfig)},
		{"POST /auth/sign-in", http.HandlerFunc(s.signIn)},
		{"POST /auth/sign-out", s.signedIn(s.signOut)},
		{"GET /auth/me", s.signedIn(s.me)},
		{"GET /admin/accounts", s.allow(auth.ManageAccounts, s.listAccounts)},
		{"POST /admin/accounts", s.allow(auth.ManageAccounts, s.createAccount)},
		{"POST /admin/accounts/{id}/role", s.allow(auth.ManageAccounts, s.changeRole)},
		{"POST /admin/accounts/{id}/disable", s.allow(auth.ManageAccounts, s.disableAccount)},
		{"POST /admin/accounts/{id}/reset", s.allow(auth.ManageAccounts, s.resetAccount)},
		{"GET /admin/api-keys", s.allow(auth.ManageAccounts, s.listAPIKeys)},
		{"POST /admin/api-keys", s.allow(auth.ManageAccounts, s.issueAPIKey)},
		{"POST /admin/api-keys/{id}/revoke", s.allow(auth.ManageAccounts, s.revokeAPIKey)},

		{"PUT /ingest/customers/{id}", s.allow(auth.IngestUpstream, s.ingestCustomer)},
		{"POST /withdrawals", s.allow(auth.SubmitWithdrawals, s.submitWithdrawal)},
		{"GET /withdrawals/{id}", s.allow(auth.TrackWithdrawals, s.trackWithdrawal)},

		{"GET /reviewer/queue", s.allow(auth.ReviewWithdrawals, s.reviewerQueue)},
		{"GET /reviewer/withdrawals", s.allow(auth.ReviewWithdrawals, s.reviewerAssigned)},
		{"GET /reviewer/withdrawals/{id}", s.allow(auth.ReviewWithdrawals, s.onWithdrawal(review.Desk.Get))},
		{
			"POST /reviewer/withdrawals/{id}/claim",
			s.allow(auth.ReviewWithdrawals, s.onWithdrawal(review.Desk.Claim)),
		},
		{"POST /reviewer/withdrawals/{id}/hold", s.allow(auth.ReviewWithdrawals, s.reviewerHold)},
		{
			"POST /reviewer/withdrawals/{id}/release",
			s.allow(auth.ReviewWithdrawals, s.onWithdrawal(review.Desk.Release)),
		},
		{
			"POST /reviewer/withdrawals/{id}/reinvestigate",
			s.allow(auth.ReviewWithdrawals, s.onWithdrawal(review.Desk.Reinvestigate)),
		},
		{"POST /reviewer/withdrawals/{id}/decision", s.allow(auth.ReviewWithdrawals, s.reviewerDecide)},

		{"GET /ops/withdrawals", s.allow(auth.ViewAllInvestigations, s.opsSearch)},
		{"GET /ops/withdrawals/{id}", s.allow(auth.ViewAllInvestigations, s.opsGet)},
		{"POST /ops/withdrawals/{id}/assign", s.allow(auth.AssignWithdrawals, s.opsAssign)},
		{"GET /ops/workload", s.allow(auth.ViewOperations, s.opsWorkload)},
		{"GET /ops/reconciliation", s.allow(auth.ViewOperations, s.opsReconciliation)},
		{"GET /ops/integrations", s.allow(auth.ViewOperations, s.opsIntegrations)},
		{"POST /ops/shadow-runs", s.allow(auth.ViewOperations, s.opsShadowRun)},
		{"POST /ops/backtests", s.allow(auth.RunBacktests, s.runBacktest)},
		{"POST /ops/backtests/columns", s.allow(auth.RunBacktests, s.inspectBacktestFile)},
		{"POST /ops/backtests/reconciliation", s.allow(auth.RunBacktests, s.runReconciliationBacktest)},
		{"GET /ops/backtests/samples/{name}", s.allow(auth.RunBacktests, s.backtestSample)},

		{"GET /compliance/decisions", s.allow(auth.ViewDecisions, s.complianceDecisions)},
		{"GET /compliance/withdrawals/{id}/audit", s.allow(auth.ViewAuditTrail, s.complianceAudit)},
		{"GET /compliance/sar-candidates", s.allow(auth.ViewSARCandidates, s.complianceSARs)},

		{"GET /cases", s.allow(auth.ViewCases, s.listCases)},
		{"GET /cases/{id}", s.allow(auth.ViewCases, s.getCase)},
		{"POST /cases/{id}/claim", s.allow(auth.ClaimCases, s.claimCase)},
		{"POST /cases/{id}/resolve", s.allow(auth.ClaimCases, s.resolveCase)},
		{"POST /cases/{id}/status-summary", s.allow(auth.ViewCases, s.statusSummary)},

		{"GET /processors", s.allow(auth.ViewProcessors, s.listProcessors)},
		{"GET /processors/{adapter}/status-maps", s.allow(auth.ViewProcessors, s.listStatusMaps)},
		{"POST /processors/{adapter}/status-maps", s.allow(auth.PublishRules, s.publishStatusMap)},
		{"POST /processors/{adapter}/reports", s.allow(auth.ReceiveProcessorReports, s.processorReport)},

		{"GET /customers/{id}", s.allow(auth.ViewCustomers, s.customerProfile)},

		{"GET /alerts", s.allow(auth.ViewCases, s.listAlerts)},
		{"GET /alerts/intake", s.allow(auth.ViewOperations, s.alertIntake)},
		{"GET /alert-policies", s.allow(auth.ViewPolicies, s.listAlertPolicies)},
		{"POST /alert-policies", s.allow(auth.PublishRules, s.publishAlertPolicy)},

		{"POST /cases/{id}/account-actions", s.allow(auth.ProposeAccountActions, s.proposeAction)},
		{"GET /account-actions", s.allow(auth.ViewAccountActions, s.listActions)},
		{"GET /account-actions/{id}", s.allow(auth.ViewAccountActions, s.getAction)},
		{"POST /account-actions/{id}/claim", s.allow(auth.DecideAccountActions, s.claimAction)},
		{"POST /account-actions/{id}/decision", s.allow(auth.DecideAccountActions, s.decideAction)},
		{"POST /account-actions/{id}/confirm", s.allow(auth.ResolveWriteBacks, s.confirmAction)},
		{"GET /write-back-failures/{id}", s.allow(auth.ResolveWriteBacks, s.getFailure)},
		{"POST /write-back-failures/{id}/claim", s.allow(auth.ResolveWriteBacks, s.claimFailure)},
		{"POST /write-back-failures/{id}/resolve", s.allow(auth.ResolveWriteBacks, s.resolveFailure)},
		{"GET /account-findings", s.allow(auth.ResolveWriteBacks, s.listAccountFindings)},

		{"POST /cases/{id}/document-requests", s.allow(auth.RequestDocuments, s.requestDocuments)},
		{"GET /document-requests", s.allow(auth.ViewDocuments, s.listDocumentRequests)},
		{"GET /document-requests/{id}", s.allow(auth.ViewDocuments, s.getDocumentRequest)},
		{"POST /document-requests/{id}/claim", s.allow(auth.ReviewDocuments, s.claimDocumentRequest)},
		{"POST /document-requests/{id}/resolve", s.allow(auth.ReviewDocuments, s.resolveDocumentRequest)},
		{"POST /document-requests/{id}/items/{item}/checks", s.allow(auth.ReviewDocuments, s.checkDocument)},
		{"POST /document-requests/{id}/items/{item}/decision", s.allow(auth.ReviewDocuments, s.decideDocument)},
		{"POST /document-requests/{id}/items/{item}/attach", s.allow(auth.RequestDocuments, s.attachDocument)},
		{"GET /document-requests/{id}/items/{item}/link", s.allow(auth.ReviewDocuments, s.documentLink)},
		{"POST /messages/{id}/send", s.allow(auth.RequestDocuments, s.sendMessage)},
		{"POST /messages/{id}/discard", s.allow(auth.RequestDocuments, s.discardMessage)},
		{"GET /document-tasks/{id}", s.allow(auth.ResolveDocumentTasks, s.getOverdue)},
		{"POST /document-tasks/{id}/claim", s.allow(auth.ResolveDocumentTasks, s.claimOverdue)},
		{"POST /document-tasks/{id}/resolve", s.allow(auth.ResolveDocumentTasks, s.resolveOverdue)},
		{"GET /message-templates", s.allow(auth.ViewProcedures, s.listMessageTemplates)},
		{"POST /message-templates", s.allow(auth.PublishRules, s.publishMessageTemplate)},

		{"PUT /ingest/markets/{id}", s.allow(auth.IngestUpstream, s.ingestMarket)},
		{"PUT /ingest/promos/{id}", s.allow(auth.IngestUpstream, s.ingestPromo)},
		{"POST /ingest/trades", s.allow(auth.IngestUpstream, s.ingestTrades)},
		{"GET /trade-reviews", s.allow(auth.ViewTrades, s.listTradeReviews)},
		{"GET /trade-reviews/{id}", s.allow(auth.ViewTrades, s.getTradeReview)},
		{"POST /trade-reviews/{id}/claim", s.allow(auth.ReviewTrades, s.claimTradeReview)},
		{"POST /trade-reviews/{id}/escalate", s.allow(auth.ReviewTrades, s.escalateTradeReview)},
		{"POST /trade-reviews/{id}/decision", s.allow(auth.ReviewTrades, s.decideTradeReview)},
		{"GET /trade-rules", s.allow(auth.ViewTrades, s.getTradeRules)},
		{"POST /trade-rules", s.allow(auth.PublishRules, s.publishTradeRules)},

		{"GET /cases/{id}/agent", s.allow(auth.ViewCases, s.getAgentSuggestion)},
		{"POST /cases/{id}/agent/run", s.allow(auth.RunAgent, s.runAgent)},
		{"GET /agent/metrics", s.allow(auth.ViewAgentMetrics, s.agentMetrics)},

		{"GET /unrecognized", s.allow(auth.ViewCases, s.listUnrecognized)},
		{"GET /cases/overview", s.allow(auth.ViewCases, s.casesOverview)},
		{"GET /ops/audit/export", s.allow(auth.ViewAuditTrail, s.exportAudit)},
		{"GET /ops/audit/checkpoints", s.allow(auth.ViewAuditTrail, s.listAuditCheckpoints)},
		{"GET /cases/{id}/unrecognized", s.allow(auth.ViewCases, s.caseUnrecognized)},

		{"GET /policies", s.allow(auth.ViewPolicies, s.listPolicies)},
		{"POST /policies", s.allow(auth.PublishRules, s.publishPolicy)},
		{"POST /policies/preview", s.allow(auth.PublishRules, s.previewPolicy)},
		{"GET /reason-codes", s.allow(auth.ViewProcedures, s.reasonCatalog)},
		{"GET /procedures", s.allow(auth.ViewProcedures, s.procedureCoverage)},
		{"GET /procedures/{case_type}/{reason_code}", s.allow(auth.ViewProcedures, s.procedureHistory)},
		{"POST /procedures", s.allow(auth.PublishRules, s.publishProcedure)},
		{"POST /procedures/sop-suggestions", s.allow(auth.PublishRules, s.suggestSOP)},

		{"GET /support/withdrawals", s.allow(auth.TrackWithdrawals, s.supportFind)},
		{"GET /support/withdrawals/{id}", s.allow(auth.TrackWithdrawals, s.trackWithdrawal)},

		{"GET /customer/withdrawals", s.allow(auth.ViewOwnWithdrawals, s.customerList)},
		{"GET /customer/withdrawals/{id}", s.allow(auth.ViewOwnWithdrawals, s.customerGet)},

		// Authenticated by HMAC signature, not a token: the provider is not a user.
		{"POST /provider/events", http.HandlerFunc(s.providerEvent)},
		{"POST /processors/{adapter}/events", http.HandlerFunc(s.processorEvent)},
		{"POST /alerts", http.HandlerFunc(s.receiveAlert)},
		{"POST /slack/events", http.HandlerFunc(s.slackEvent)},
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range s.routes() {
		mux.Handle(r.pattern, r.handler)
	}
	return traced(mux)
}

// Patterns lists every route, for the contract test that keeps api/openapi.yaml in step.
func (s *Server) Patterns() []string {
	var patterns []string
	for _, r := range s.routes() {
		patterns = append(patterns, r.pattern)
	}
	return patterns
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.pool.Ping(r.Context()); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(s.openAPI)
}
