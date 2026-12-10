package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"payoutreview/api"
	"payoutreview/internal/accounts"
	"payoutreview/internal/actions"
	"payoutreview/internal/agent"
	"payoutreview/internal/alerts"
	"payoutreview/internal/backtest"
	"payoutreview/internal/cases"
	"payoutreview/internal/compliance"
	"payoutreview/internal/documents"
	"payoutreview/internal/domain"
	"payoutreview/internal/ingest"
	"payoutreview/internal/intake"
	"payoutreview/internal/investigation"
	"payoutreview/internal/ops"
	"payoutreview/internal/processor"
	"payoutreview/internal/provider"
	"payoutreview/internal/review"
	"payoutreview/internal/rules"
	"payoutreview/internal/shadow"
	"payoutreview/internal/tracking"
	"payoutreview/internal/trades"
	"payoutreview/internal/unknowns"
	"payoutreview/internal/views"
)

// Partners build from api/openapi.yaml alone, so these tests fail the build whenever the
// contract and the code drift apart.

type spec struct {
	Paths      map[string]map[string]any `yaml:"paths"`
	Components struct {
		Schemas map[string]struct {
			Properties map[string]any `yaml:"properties"`
			Enum       []string       `yaml:"enum"`
		} `yaml:"schemas"`
	} `yaml:"components"`
}

func loadSpec(t *testing.T) spec {
	t.Helper()
	var s spec
	if err := yaml.Unmarshal(api.OpenAPI, &s); err != nil {
		t.Fatalf("api/openapi.yaml: %v", err)
	}
	return s
}

func TestEveryRouteIsDocumentedAndEveryDocumentedRouteExists(t *testing.T) {
	var documented []string
	for path, operations := range loadSpec(t).Paths {
		for method := range operations {
			documented = append(documented, strings.ToUpper(method)+" "+path)
		}
	}
	served := (&Server{}).Patterns()
	slices.Sort(documented)
	slices.Sort(served)
	if !slices.Equal(documented, served) {
		t.Fatalf("routes differ from the contract\nserved:     %v\ndocumented: %v", served, documented)
	}
}

// The Go type that each documented schema is serialized from.
var schemaTypes = map[string]any{
	"Problem":                 domain.Problem{},
	"Error":                   errorBody{},
	"Case":                    cases.Case{},
	"CaseSummary":             cases.Summary{},
	"CaseDetail":              caseDetail{},
	"CustomerSnapshot":        ingest.Snapshot{},
	"SnapshotPaymentMethod":   ingest.PaymentMethod{},
	"SnapshotDeposit":         ingest.Deposit{},
	"SnapshotBet":             ingest.Bet{},
	"SnapshotBonus":           ingest.Bonus{},
	"SnapshotRiskAlert":       ingest.RiskAlert{},
	"SnapshotPayout":          ingest.Payout{},
	"SnapshotLedgerEntry":     ingest.LedgerEntry{},
	"IngestCounts":            ingest.Counts{},
	"IngestResult":            ingest.Result{},
	"WithdrawalRequest":       intake.Request{},
	"Receipt":                 receipt{},
	"Step":                    tracking.Step{},
	"Tracking":                tracking.Tracking{},
	"Summary":                 views.Summary{},
	"Reason":                  investigation.Reason{},
	"CheckResult":             investigation.CheckResult{},
	"RecommendationDetail":    views.Recommendation{},
	"Decision":                views.Decision{},
	"Investigation":           views.Investigation{},
	"CustomerContext":         views.CustomerContext{},
	"CustomerProfile":         views.CustomerProfile{},
	"DepositLine":             views.DepositLine{},
	"WithdrawalLine":          views.WithdrawalLine{},
	"HoldRequest":             holdRequest{},
	"DecisionRequest":         review.DecisionRequest{},
	"AssignRequest":           assignRequest{},
	"ReviewerLoad":            ops.ReviewerLoad{},
	"Workload":                ops.Workload{},
	"Finding":                 ops.Finding{},
	"ProviderEvent":           views.ProviderEvent{},
	"Reconciliation":          ops.Reconciliation{},
	"ShadowItem":              shadow.Item{},
	"ShadowRequest":           shadowRequest{},
	"Disagreement":            shadow.Disagreement{},
	"ShadowReport":            shadow.Report{},
	"BacktestOptions":         backtest.Options{},
	"BacktestReason":          backtest.Reason{},
	"BacktestDisagreement":    backtest.Disagreement{},
	"BacktestNotScored":       backtest.NotScored{},
	"BacktestRowProblem":      backtest.RowProblem{},
	"BacktestDuplicate":       backtest.Duplicate{},
	"BacktestWorkload":        backtest.Workload{},
	"BacktestReport":          backtest.Report{},
	"BacktestColumns":         backtest.Columns{},
	"ReconcileOptions":        backtest.ReconcileOptions{},
	"ReconcileReport":         backtest.ReconcileReport{},
	"DecisionRecord":          compliance.DecisionRecord{},
	"AuditEvent":              compliance.AuditEvent{},
	"AuditTrail":              compliance.AuditTrail{},
	"SARCandidate":            compliance.SARCandidate{},
	"CustomerWithdrawal":      tracking.CustomerView{},
	"ProviderEventRequest":    provider.Event{},
	"ProviderAck":             provider.Ack{},
	"ReasonInfo":              investigation.ReasonInfo{},
	"ThresholdField":          rules.Field{},
	"Autonomy":                rules.Autonomy{},
	"AutonomyRequest":         rules.AutonomyRequest{},
	"PolicyChange":            rules.Change{},
	"PolicyVersion":           rules.PolicyVersion{},
	"PolicyHistory":           rules.History{},
	"PublishPolicyRequest":    rules.PublishPolicyRequest{},
	"PolicyFlip":              shadow.Flip{},
	"PolicyComparison":        shadow.Comparison{},
	"Procedure":               rules.Procedure{},
	"FromSuggestion":          rules.FromSuggestion{},
	"PublishProcedureRequest": rules.PublishProcedureRequest{},
	"CoverageRow":             rules.CoverageRow{},
	"ProcedureCoverage":       rules.Coverage{},
	"ReasonProcedure":         views.ReasonProcedure{},
	"SimilarCase":             views.SimilarCase{},
	"SOPRequest":              sopRequest{},
	"SOPSuggestion":           rules.Suggestion{},
	"SOPSuggestions":          rules.SOPSuggestions{},
	"ProcessorCaseRef":        processor.CaseRef{},
	"ProcessorAck":            processor.Ack{},
	"ProcessorEventsAck":      processorEventsAck{},
	"ProcessorAdapter":        adapterView{},
	"CurrentStatusMap":        processor.CurrentMap{},
	"StatusMapVersion":        statusMapVersion{},
	"StatusMapChange":         processor.MapChange{},
	"StatusMapPublished":      processor.Published{},
	"ProcessorRowProblem":     processor.RowProblem{},
	"ProcessorDiscrepancy":    processor.Discrepancy{},
	"ProcessorReportSummary":  processor.ReportSummary{},
	"CaseResolutionRequest":   processor.Resolution{},
	"ProcessorCaseSubject":    processor.CaseSubject{},
	"ProcessorFact":           processor.Fact{},
	"ProcessorResolution":     processor.ResolutionRecord{},
	"ProcessorCaseEvent":      processor.CaseEvent{},
	"ProcessorCaseLink":       caseLink{},
	"ProcessorCaseDetail":     processorDetail{},
	"StatusEvidence":          processor.Evidence{},
	"StatusEvidenceRow":       processor.EvidenceRow{},
	"StatusDraftClaim":        processor.Claim{},
	"StatusDraftSuggestion":   processor.Suggested{},
	"StatusDraft":             processor.Draft{},
	"AccountActionProposal":   actions.Proposal{},
	"AccountActionProposed":   actions.Proposed{},
	"AccountActionSummary":    actions.Summary{},
	"AccountActionPage":       actionPage{},
	"AccountActionDecision":   actions.Decision{},
	"WriteBackView":           actions.WriteBackView{},
	"AccountFinding":          actions.Finding{},
	"WriteBackHealth":         actions.WriteBackHealth{},
	"WriteBackFailure":        failurePage{},
	"WriteBackFix":            actions.Fix{},
	"NoteRequest":             noteBody{},
	"Address":                 ingest.Address{},
	"Alert":                   alerts.Alert{},
	"AlertAck":                alerts.Ack{},
	"SlackAck":                alerts.SlackAck{},
	"AlertItem":               alerts.Item{},
	"AlertFacts":              alerts.Facts{},
	"AlertQueue":              alertQueue{},
	"AlertPolicy":             alerts.Policy{},
	"AlertPolicyChange":       alerts.PolicyChange{},
	"AlertKind":               alertKindInfo{},
	"AlertPolicies":           alertPolicies{},
	"AlertVolume":             alerts.VolumeRow{},
	"AlertRefusal":            alerts.RefusalRow{},
	"SlackHealth":             alerts.SlackHealth{},
	"AlertIntake":             alerts.Intake{},
	"AlertEvent":              alerts.Event{},
	"SlackPost":               alerts.SlackPost{},
	"SharedAddressFact":       alerts.SharedAddressFact{},
	"MultipleAccountsFact":    alerts.MultipleFact{},
	"MethodName":              alerts.MethodName{},
	"NameOnPaymentFact":       alerts.NameFact{},
	"Enrichment":              alerts.Enrichment{},
	"AlertDetail":             alertDetail{},
	"DocumentRequestNew":      documents.NewRequest{},
	"DocumentRequested":       documents.Requested{},
	"DocumentVendor":          documents.Vendor{},
	"DocumentRequest":         documents.Request{},
	"DocumentQueue":           documentQueue{},
	"DocumentCheckAnswer":     documents.CheckAnswer{},
	"DocumentAnswer":          documents.Answer{},
	"DocumentCheckLine":       documents.CheckLine{},
	"DocumentItem":            documents.Item{},
	"OutboundMessage":         documents.Message{},
	"DocumentPayoutMethod":    documents.PayoutMethod{},
	"DocumentOnFile":          documents.OnFile{},
	"DocumentDetail":          documents.Detail{},
	"DocumentRequestPage":     documentPage{},
	"DocumentItemDecision":    documents.ItemDecision{},
	"DocumentAttach":          documents.Attach{},
	"DocumentLink":            documents.Link{},
	"DocumentResolved":        documents.Resolved{},
	"DocumentResolvedPage":    resolvedPage{},
	"MessageSend":             documents.Send{},
	"MessageResult":           messageResult{},
	"DocumentTask":            overduePage{},
	"DocumentTaskFix":         documents.OverdueFix{},
	"MessageTemplate":         documents.Template{},
	"MessageTemplateChange":   documents.TemplateChange{},
	"MessageTemplates":        messageTemplates{},
	"Market":                  trades.Market{},
	"MarketReceived":          marketReceived{},
	"Promo":                   trades.Promo{},
	"PromoResult":             trades.PromoResult{},
	"Trade":                   trades.Trade{},
	"TradeBatch":              tradeBatch{},
	"TradeChecks":             trades.Checked{},
	"TradesReceived":          tradesReceived{},
	"TradeReviewSummary":      trades.Summary{},
	"TradeReviewQueue":        tradeReviewQueue{},
	"TradeReason":             trades.Reason{},
	"TradeCheckResult":        trades.Result{},
	"TradeCheckRun":           trades.CheckRun{},
	"TradeRow":                trades.TradeRow{},
	"PromoTerms":              trades.Terms{},
	"TradeBonus":              trades.Bonus{},
	"TradeGroupMember":        trades.Member{},
	"TradeNotice":             trades.Notice{},
	"TradeReviewPage":         tradeReviewPage{},
	"TradeEscalation":         trades.Escalation{},
	"TradeDecision":           trades.Decision{},
	"TradeDecided":            trades.Decided{},
	"TradeDecidedPage":        tradeDecided{},
	"TradeRuleField":          trades.Field{},
	"TradePolicyVersion":      trades.PolicyVersion{},
	"TradePolicyChange":       trades.PolicyChange{},
	"TradeRules":              tradeRules{},
	"AgentView":               agentView{},
	"AgentCite":               agent.Cite{},
	"AgentClaim":              agent.ShownClaim{},
	"AgentProposal":           agent.Proposal{},
	"AgentDropped":            agent.Dropped{},
	"AgentSuggestion":         agent.Suggestion{},
	"AgentTimeGroup":          agent.TimeGroup{},
	"AgentRunCount":           agent.RunCount{},
	"AgentMetrics":            agent.Metrics{},
	"UnrecognizedCause":       unknowns.Cause{},
	"CaseOverview":            caseOverview{},
	"AuditCheckpoints":        auditCheckpoints{},
	"AuditCheckpoint":         auditCheckpoint{},
	"AuthConfig":              authConfig{},
	"SignInOutcome":           accounts.Outcome{},
	"Session":                 accounts.Session{},
	"Enrolment":               accounts.Enrolment{},
	"Me":                      me{},
	"StaffAccounts":           staffAccounts{},
	"APIKeys":                 apiKeys{},
	"APIKey":                  accounts.KeyInfo{},
	"NewAPIKey":               accounts.NewKey{},
	"IssuedAPIKey":            accounts.IssuedKey{},
	"Integrations":            integrationsPage{},
	"Integration":             Integration{},
	"StaffAccount":            staffAccount{},
	"UnrecognizedCauses":      unrecognizedCauses{},
	"UnrecognizedValue":       unknowns.Evidence{},
	"UnrecognizedEvidence":    unrecognizedEvidence{},
}

func TestEverySchemaMatchesTheFieldsTheCodeSends(t *testing.T) {
	schemas := loadSpec(t).Components.Schemas
	for name, value := range schemaTypes {
		schema, documented := schemas[name]
		if !documented {
			t.Errorf("schema %s is not in api/openapi.yaml", name)
			continue
		}
		var properties []string
		for property := range schema.Properties {
			properties = append(properties, property)
		}
		fields := jsonFields(reflect.TypeOf(value))
		slices.Sort(properties)
		slices.Sort(fields)
		if !slices.Equal(properties, fields) {
			t.Errorf("%s: code sends %v, contract documents %v", name, fields, properties)
		}
	}
}

// jsonFields lists a struct's JSON names, flattening embedded structs as encoding/json does.
func jsonFields(typ reflect.Type) []string {
	var fields []string
	for field := range typ.Fields() {
		if field.Anonymous {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			fields = append(fields, jsonFields(embedded)...)
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields = append(fields, name)
		}
	}
	return fields
}

func TestEveryReasonCodeIsDocumented(t *testing.T) {
	documented := loadSpec(t).Components.Schemas["ReasonCode"].Enum
	declared := reasonCodesDeclaredIn(t, "../investigation/results.go")
	slices.Sort(documented)
	slices.Sort(declared)
	if !slices.Equal(documented, declared) {
		t.Fatalf("reason codes differ\ndeclared:   %v\ndocumented: %v", declared, documented)
	}
}

// reasonCodesDeclaredIn reads the ReasonCode constants from source, so no hand-kept list can lag.
func reasonCodesDeclaredIn(t *testing.T, path string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || spec.Type == nil || len(spec.Values) != 1 {
			return true
		}
		if ident, ok := spec.Type.(*ast.Ident); ok && ident.Name == "ReasonCode" {
			value, _ := strconv.Unquote(spec.Values[0].(*ast.BasicLit).Value)
			codes = append(codes, value)
		}
		return true
	})
	return codes
}
