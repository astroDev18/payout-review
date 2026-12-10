// Package domain holds the vocabulary every part of the service shares. It imports nothing
// from the rest of the service, so the database layer can use these types directly.
package domain

type Role string

const (
	RolePlatform          Role = "platform" // The operator's wallet/withdrawal system.
	RoleReviewer          Role = "reviewer"
	RoleOpsAdmin          Role = "ops_admin"
	RoleFinanceCompliance Role = "finance_compliance"
	RoleSupport           Role = "support"
	RoleCustomer          Role = "customer"
	RoleAutomatedReviewer Role = "automated_reviewer"
	RoleSystem            Role = "system" // In-process actors: provider callbacks, the reconciler.
	// The agent worker (step 10): reads evidence and drafts suggestions; never decides or sends.
	RoleAgent Role = "agent"
)

type WithdrawalStatus string

const (
	StatusReceived  WithdrawalStatus = "received"
	StatusQueued    WithdrawalStatus = "queued"
	StatusClaimed   WithdrawalStatus = "claimed"
	StatusOnHold    WithdrawalStatus = "on_hold"
	StatusApproved  WithdrawalStatus = "approved"
	StatusRejected  WithdrawalStatus = "rejected"
	StatusSubmitted WithdrawalStatus = "submitted"
	StatusPaid      WithdrawalStatus = "paid"
	StatusFailed    WithdrawalStatus = "failed"
)

type Recommendation string

const (
	RecommendApprove Recommendation = "approve"
	RecommendHold    Recommendation = "hold"
	RecommendReject  Recommendation = "reject"
)

// DecisionOutcome is a human's final call. A human hold is a review action, not a decision.
type DecisionOutcome string

const (
	DecideApprove DecisionOutcome = "approve"
	DecideReject  DecisionOutcome = "reject"
)

type AuditAction string

const (
	ActionReceived              AuditAction = "received"
	ActionInvestigated          AuditAction = "investigated"
	ActionAssigned              AuditAction = "assigned"
	ActionClaimed               AuditAction = "claimed"
	ActionReassigned            AuditAction = "reassigned"
	ActionHeld                  AuditAction = "held"
	ActionReleased              AuditAction = "released"
	ActionReinvestigated        AuditAction = "reinvestigated"
	ActionApproved              AuditAction = "approved"
	ActionRejected              AuditAction = "rejected"
	ActionProviderAcknowledged  AuditAction = "provider_acknowledged"
	ActionProviderConfirmedPaid AuditAction = "provider_confirmed_paid"
	ActionProviderFailed        AuditAction = "provider_failed"
	ActionProviderEventRefused  AuditAction = "provider_event_refused"
	ActionMismatchFlagged       AuditAction = "mismatch_flagged"

	// Processor cases (step 5).
	ActionOpened              AuditAction = "opened"
	ActionProcessorEvent      AuditAction = "processor_event"
	ActionLinked              AuditAction = "linked"
	ActionResolved            AuditAction = "resolved"
	ActionWrittenOff          AuditAction = "written_off"
	ActionDismissed           AuditAction = "dismissed"
	ActionMatched             AuditAction = "matched"
	ActionReversedByProcessor AuditAction = "reversed_by_processor"
	ActionAutoResolved        AuditAction = "auto_resolved"
	ActionStatusMapPublished  AuditAction = "status_map_published"

	// Alerts (step 6).
	ActionAlertUpdated         AuditAction = "alert_updated"
	ActionAlertEdited          AuditAction = "alert_edited"
	ActionAlertDeleted         AuditAction = "alert_deleted"
	ActionReopened             AuditAction = "reopened"
	ActionActioned             AuditAction = "actioned"
	ActionCustomerLinked       AuditAction = "customer_linked"
	ActionAlertPolicyPublished AuditAction = "alert_policy_published"

	// Account actions (step 7).
	ActionActionProposed           AuditAction = "action_proposed"
	ActionActionRefused            AuditAction = "action_refused"
	ActionActionApproved           AuditAction = "action_approved"
	ActionActionRejected           AuditAction = "action_rejected"
	ActionActionWithdrawn          AuditAction = "action_withdrawn"
	ActionWriteBackAttempted       AuditAction = "write_back_attempted"
	ActionWriteBackApplied         AuditAction = "write_back_applied"
	ActionWriteBackFailed          AuditAction = "write_back_failed"
	ActionWriteBackConfirmedByHand AuditAction = "write_back_confirmed_manually"
	ActionAccountMismatchFound     AuditAction = "account_mismatch_found"

	// Step 8: document requests.
	ActionDocumentsRequested   AuditAction = "documents_requested"
	ActionVendorRequestCreated AuditAction = "vendor_request_created"
	ActionVendorUnreachable    AuditAction = "vendor_unreachable"
	ActionVendorReachable      AuditAction = "vendor_reachable"
	ActionDocumentReceived     AuditAction = "document_received"
	ActionDocumentAttached     AuditAction = "document_attached"
	ActionDocumentChecked      AuditAction = "document_checked"
	ActionVendorDisagreement   AuditAction = "vendor_disagreement"
	ActionDocumentAccepted     AuditAction = "document_accepted"
	ActionDocumentRejected     AuditAction = "document_rejected"
	ActionDocumentViewed       AuditAction = "document_viewed"
	ActionDocumentsReceived    AuditAction = "documents_received"
	ActionDocumentsAccepted    AuditAction = "documents_accepted"
	ActionDocumentsRejected    AuditAction = "documents_rejected"
	ActionExpired              AuditAction = "expired"
	ActionFollowUpRequested    AuditAction = "follow_up_requested"
	ActionMessageDrafted       AuditAction = "message_drafted"
	ActionMessageSent          AuditAction = "message_sent"
	ActionMessageSendFailed    AuditAction = "message_send_failed"
	ActionMessageDiscarded     AuditAction = "message_discarded"
	ActionTemplatePublished    AuditAction = "template_published"
	// Trade reviews (step 9).
	ActionTradesChecked          AuditAction = "trades_checked"
	ActionEscalated              AuditAction = "escalated"
	ActionEscalationNotified     AuditAction = "escalation_notified"
	ActionEscalationNotifyFailed AuditAction = "escalation_notify_failed"
	ActionDecided                AuditAction = "decided"
	// The agent worker (step 10).
	ActionAgentStep            AuditAction = "agent_step"
	ActionAgentSuggested       AuditAction = "agent_suggested"
	ActionAgentFallback        AuditAction = "agent_fallback"
	ActionAgentClaimDropped    AuditAction = "agent_claim_dropped"
	ActionAgentProposalDropped AuditAction = "agent_proposal_dropped"
	ActionAgentRunDiscarded    AuditAction = "agent_run_discarded"
)

type ProviderEventOutcome string

const (
	ProviderApplied                  ProviderEventOutcome = "applied"
	ProviderNoChange                 ProviderEventOutcome = "no_change"
	ProviderRefusedUnknownStatus     ProviderEventOutcome = "refused_unknown_status"
	ProviderRefusedUnknownWithdrawal ProviderEventOutcome = "refused_unknown_withdrawal"
	ProviderRefusedIllegalTransition ProviderEventOutcome = "refused_illegal_transition"
)

type FindingKind string

const (
	FindingApprovedNotAcknowledged FindingKind = "approved_not_acknowledged"
	FindingSubmittedNotConfirmed   FindingKind = "submitted_not_confirmed"
	FindingChargedBackAfterPayout  FindingKind = "charged_back_after_payout"
)

// In-process actors. They are seeded users, so every audit event names who acted.
const (
	ActorAutomatedReviewer = "automated-reviewer"
	ActorPaymentProvider   = "payment-provider"
	ActorAlertIntake       = "alert-intake" // Alerts from webhooks and Slack.
	ActorReconciler        = "reconciler"
	ActorDocuments         = "documents" // The document worker: vendor requests, results, reminders, expiry.
	ActorTrades            = "trades"    // Runs the trade checks and sends escalation notices.
	ActorAgent             = "agent"     // The agent worker: read and draft only.
)

// The payment processors an adapter exists for (internal/processor). The two "_example" adapters
// are examples built from public documentation, not partnerships.
const (
	ProcessorGeneric          = "generic"
	ProcessorAeropayExample   = "aeropay_example"
	ProcessorPayNearMeExample = "paynearme_example"
	ProcessorSimulator        = "simulator"
)

var Processors = []string{ProcessorGeneric, ProcessorAeropayExample, ProcessorPayNearMeExample, ProcessorSimulator}
