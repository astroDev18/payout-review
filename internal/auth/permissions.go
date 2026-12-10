// Package auth verifies identity-service tokens and says who may do what.
package auth

import (
	"slices"

	"payoutreview/internal/domain"
)

type Permission string

const (
	SubmitWithdrawals     Permission = "submit_withdrawals"
	IngestUpstream        Permission = "ingest_upstream"   // Push customer, wallet and payments data.
	TrackWithdrawals      Permission = "track_withdrawals" // Status and steps, never reasons or evidence.
	ViewOwnWithdrawals    Permission = "view_own_withdrawals"
	ReviewWithdrawals     Permission = "review_withdrawals"
	ViewAllInvestigations Permission = "view_all_investigations"
	AssignWithdrawals     Permission = "assign_withdrawals"
	ViewOperations        Permission = "view_operations"
	ViewDecisions         Permission = "view_decisions"
	ViewAuditTrail        Permission = "view_audit_trail"
	ViewSARCandidates     Permission = "view_sar_candidates"
	ViewCustomers         Permission = "view_customers" // A customer's account and withdrawals, to compare links.
	ViewCases             Permission = "view_cases"     // The unified queue; reviewers see only unclaimed and their own.
	ClaimCases            Permission = "claim_cases"
	ViewPolicies          Permission = "view_policies"   // Threshold versions and what each changed.
	ViewProcedures        Permission = "view_procedures" // Written procedures and their coverage.
	PublishRules          Permission = "publish_rules"   // Publish a threshold or procedure version.
	RunBacktests          Permission = "run_backtests"   // Score an uploaded file; nothing is stored.
	ViewProcessors        Permission = "view_processors" // Adapters, their status maps and versions.
	// Upload a processor's decline or chargeback report; every row becomes a fact or a case.
	ReceiveProcessorReports Permission = "receive_processor_reports"
	// Account actions (step 7): propose from a case, claim and decide (the action's category
	// narrows who may approve), and fix write-backs that didn't land.
	ProposeAccountActions Permission = "propose_account_actions"
	DecideAccountActions  Permission = "decide_account_actions"
	ViewAccountActions    Permission = "view_account_actions"
	ResolveWriteBacks     Permission = "resolve_write_backs"
	// Document requests (step 8): ask for documents and send the customer messages; review them
	// (claim, checklist, decide, open a document at the vendor); see them; and, as the risk
	// lead, handle requests that expired.
	RequestDocuments     Permission = "request_documents"
	ReviewDocuments      Permission = "review_documents"
	ViewDocuments        Permission = "view_documents"
	ResolveDocumentTasks Permission = "resolve_document_tasks"
	// Trade reviews (step 9): see them and the trade rules; work them (claim, escalate, decide).
	ViewTrades   Permission = "view_trades"
	ReviewTrades Permission = "review_trades"
	// The agent worker (step 10): people re-run it on a case; ops see its spend and effect. The
	// agent itself only reads and drafts: DraftSuggestions is its own, and opens no route that
	// changes anything.
	RunAgent         Permission = "run_agent"
	ViewAgentMetrics Permission = "view_agent_metrics"
	DraftSuggestions Permission = "draft_suggestions"

	ManageAccounts Permission = "manage_accounts" // Add, re-role, disable and reset staff sign-ins.
)

// rolePermissions is the whole access policy. Adding an audience, such as auditors, is a new
// Role and one line here.
var rolePermissions = map[domain.Role][]Permission{
	domain.RolePlatform: {IngestUpstream, SubmitWithdrawals, TrackWithdrawals, ReceiveProcessorReports},
	domain.RoleReviewer: {
		ReviewWithdrawals, ViewCustomers, ViewCases, ClaimCases, ViewProcedures, ViewProcessors,
		ProposeAccountActions, DecideAccountActions, ViewAccountActions,
		RequestDocuments, ReviewDocuments, ViewDocuments,
		ViewTrades, ReviewTrades, RunAgent,
	},
	domain.RoleOpsAdmin: {
		TrackWithdrawals, ViewAllInvestigations, AssignWithdrawals, ViewOperations,
		ViewDecisions, ViewAuditTrail, ViewSARCandidates, ViewCustomers, ViewCases,
		ViewPolicies, ViewProcedures, PublishRules, RunBacktests, ViewProcessors, ReceiveProcessorReports,
		ProposeAccountActions, DecideAccountActions, ViewAccountActions, ResolveWriteBacks,
		RequestDocuments, ViewDocuments, ResolveDocumentTasks,
		ViewTrades, ReviewTrades, RunAgent, ViewAgentMetrics, ManageAccounts,
	},
	domain.RoleFinanceCompliance: {
		ViewDecisions, ViewAuditTrail, ViewSARCandidates, ViewPolicies, ViewProcedures,
		ProposeAccountActions, DecideAccountActions, ViewAccountActions,
		RequestDocuments, ReviewDocuments, ViewDocuments,
		ViewTrades, ReviewTrades, RunAgent,
	},
	domain.RoleSupport:  {TrackWithdrawals},
	domain.RoleCustomer: {ViewOwnWithdrawals},
	// These act in-process only; a token for them opens nothing.
	domain.RoleAutomatedReviewer: {},
	domain.RoleSystem:            {},
	// Read and draft only: no permission here changes a case, decides, approves, restricts, pays
	// or sends. A test calls every changing route with an agent token and expects a refusal.
	domain.RoleAgent: {ViewCases, ViewCustomers, ViewProcedures, ViewProcessors, ViewAccountActions,
		ViewDocuments, ViewTrades, DraftSuggestions},
}

func Allows(role domain.Role, permission Permission) bool {
	return slices.Contains(rolePermissions[role], permission)
}
