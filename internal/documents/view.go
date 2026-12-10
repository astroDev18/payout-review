package documents

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// CheckTitles are the checklist lines in words.
var CheckTitles = map[string]string{
	"name_matches":         "Name matches the account",
	"not_expired":          "Not expired (or recent enough)",
	"address_matches":      "Address matches the account",
	"bank_account_matches": "Bank account matches the payout method",
	"likeness_matches":     "Face matches the photo ID",
}

// Vendor is the request's delivery to the KYC vendor.
type Vendor struct {
	Name          string     `json:"name"`
	State         string     `json:"state"` // pending, created, unreachable
	RequestID     *string    `json:"request_id"`
	Attempts      int32      `json:"attempts"`
	LastError     *string    `json:"last_error"`
	DownSince     *time.Time `json:"down_since"`
	NextAttemptAt time.Time  `json:"next_attempt_at"`
}

// Request is a document request as the queue shows it.
type Request struct {
	ID                uuid.UUID  `json:"id"`
	CustomerID        string     `json:"customer_id"`
	Status            string     `json:"status"`
	AssigneeID        *string    `json:"assignee_id"`
	Documents         []string   `json:"documents"`
	Received          int        `json:"received"`
	ReasonCode        string     `json:"reason_code"`
	Reason            string     `json:"reason"`
	DeadlineDays      int32      `json:"deadline_days"`
	Deadline          *time.Time `json:"deadline"` // Starts when the request reaches the customer.
	NextReminderAt    *time.Time `json:"next_reminder_at"`
	RemindersDrafted  int32      `json:"reminders_drafted"`
	ProposeUnrestrict bool       `json:"propose_unrestrict"`
	RequestedBy       string     `json:"requested_by"`
	RequestedAt       time.Time  `json:"requested_at"`
	RequestedFrom     *uuid.UUID `json:"requested_from"`
	FollowUpOf        *uuid.UUID `json:"follow_up_of"`
	OverdueCaseID     *uuid.UUID `json:"overdue_case_id"`
	Vendor            Vendor     `json:"vendor"`
	// Who the request waits on: vendor (unreachable or not yet created), customer, reviewer, or
	// nobody once closed.
	WaitingOn string `json:"waiting_on"`
}

// CheckLine is one checklist line on a document: the vendor's finding and the latest answer.
type CheckLine struct {
	Check      string  `json:"check"`
	Title      string  `json:"title"`
	VendorSaid *string `json:"vendor_said"`
	Latest     *Answer `json:"latest"`
}

// Answer is a recorded checklist answer.
type Answer struct {
	ID         int64     `json:"id"`
	Check      string    `json:"check"`
	Result     string    `json:"result"`
	Note       *string   `json:"note"`
	VendorSaid *string   `json:"vendor_said"`
	Disagrees  bool      `json:"disagrees"`
	CheckedBy  string    `json:"checked_by"`
	CheckedAt  time.Time `json:"checked_at"`
}

// Item is one asked-for document: the vendor's reference and result, never the file.
type Item struct {
	ID             int64           `json:"id"`
	Kind           string          `json:"kind"`
	Title          string          `json:"title"`
	State          string          `json:"state"`
	DocumentRef    *string         `json:"document_ref"`
	VendorResult   *string         `json:"vendor_result"`
	VendorFindings map[string]bool `json:"vendor_findings"`
	ReceivedVia    *string         `json:"received_via"`
	ReceivedAt     *time.Time      `json:"received_at"`
	AttachedBy     *string         `json:"attached_by"`
	AttachNote     *string         `json:"attach_note"`
	DecidedBy      *string         `json:"decided_by"`
	DecidedAt      *time.Time      `json:"decided_at"`
	RejectReason   *string         `json:"reject_reason"`
	Checklist      []CheckLine     `json:"checklist"`
	History        []Answer        `json:"history"`
}

// Message is a customer message: the draft, and what was sent, by whom.
type Message struct {
	ID              uuid.UUID  `json:"id"`
	Kind            string     `json:"kind"`
	Template        string     `json:"template"`
	TemplateVersion int32      `json:"template_version"`
	Subject         string     `json:"subject"`
	Body            string     `json:"body"`
	FinalBody       *string    `json:"final_body"`
	State           string     `json:"state"`
	DraftedBy       string     `json:"drafted_by"`
	DraftedAt       time.Time  `json:"drafted_at"`
	SentBy          *string    `json:"sent_by"`
	SentAt          *time.Time `json:"sent_at"`
	TicketID        *string    `json:"ticket_id"`
	LastError       *string    `json:"last_error"`
	DiscardedBy     *string    `json:"discarded_by"`
}

// OnFile is what the reviewer compares the documents against.
type OnFile struct {
	FullName      string          `json:"full_name"`
	Address       json.RawMessage `json:"address"`
	PayoutMethods []PayoutMethod  `json:"payout_methods"`
	AccountStatus string          `json:"account_status"`
	KYCStatus     string          `json:"kyc_status"`
}

type PayoutMethod struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	HolderName string `json:"holder_name"`
}

// Detail is a request's own page.
type Detail struct {
	Case     cases.Case `json:"case"`
	Request  Request    `json:"request"`
	Items    []Item     `json:"items"`
	Messages []Message  `json:"messages"`
	OnFile   *OnFile    `json:"on_file"`
}

func requestOf(r db.DocumentRequest, c db.Case, items []db.DocumentItem) Request {
	out := Request{
		ID: r.ID, CustomerID: r.CustomerID, Status: c.Status, AssigneeID: c.AssigneeID, Documents: []string{},
		ReasonCode: r.ReasonCode, Reason: r.Reason, DeadlineDays: r.DeadlineDays, RemindersDrafted: r.RemindersDrafted,
		ProposeUnrestrict: r.ProposeUnrestrict, RequestedBy: r.RequestedBy, RequestedAt: r.RequestedAt,
		RequestedFrom: r.RequestedFrom, FollowUpOf: r.FollowUpOf, OverdueCaseID: r.OverdueCaseID,
		Vendor: Vendor{Name: r.Vendor, State: r.VendorState, RequestID: r.VendorRequestID, Attempts: r.VendorAttempts,
			LastError: r.VendorError, NextAttemptAt: r.NextVendorAttemptAt},
	}
	if r.Deadline.Valid {
		out.Deadline = &r.Deadline.Time
	}
	if r.NextReminderAt.Valid {
		out.NextReminderAt = &r.NextReminderAt.Time
	}
	if r.VendorDownSince.Valid {
		out.Vendor.DownSince = &r.VendorDownSince.Time
	}
	for _, item := range items {
		out.Documents = append(out.Documents, item.Kind)
		if item.State != "requested" {
			out.Received++
		}
	}
	switch {
	case c.Status == "requested" && (r.VendorState != "created"):
		out.WaitingOn = "vendor"
	case c.Status == "requested":
		out.WaitingOn = "customer"
	case c.Status == "received" || c.Status == "under_review":
		out.WaitingOn = "reviewer"
	default:
		out.WaitingOn = "nobody"
	}
	return out
}

// List is the document queue.
func List(ctx context.Context, q *db.Queries, statuses []string) ([]Request, error) {
	rows, err := q.ListDocumentRequests(ctx, statuses)
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, row := range rows {
		items, err := q.ListDocumentItems(ctx, row.DocumentRequest.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, requestOf(row.DocumentRequest, row.Case, items))
	}
	return out, nil
}

// Detailed is one request with its documents, checklist answers and messages; nil if the ID
// isn't a document request.
func Detailed(ctx context.Context, q *db.Queries, id uuid.UUID) (*Detail, error) {
	c, err := store.Optional(q.GetCase(ctx, id))
	if err != nil || c == nil || c.CaseType != "document_request" {
		return nil, err
	}
	r, err := q.GetDocumentRequest(ctx, id)
	if err != nil {
		return nil, err
	}
	items, err := q.ListDocumentItems(ctx, id)
	if err != nil {
		return nil, err
	}
	checks, err := q.ListDocumentChecks(ctx, id)
	if err != nil {
		return nil, err
	}
	checklist, err := q.DocumentChecklist(ctx)
	if err != nil {
		return nil, err
	}
	d := &Detail{Case: cases.View(*c), Request: requestOf(r, *c, items), Items: []Item{}, Messages: []Message{}}
	for _, row := range items {
		d.Items = append(d.Items, itemOf(row, checks, checklist))
	}
	messages, err := q.ListCaseMessages(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, m := range messages {
		d.Messages = append(d.Messages, messageOf(m))
	}
	customer, err := store.Optional(q.GetCustomer(ctx, r.CustomerID))
	if err != nil || customer == nil {
		return d, err
	}
	methods, err := q.ListPaymentMethods(ctx, r.CustomerID)
	if err != nil {
		return nil, err
	}
	d.OnFile = &OnFile{FullName: customer.FullName, Address: customer.Address, PayoutMethods: []PayoutMethod{},
		AccountStatus: customer.AccountStatus, KYCStatus: customer.KycStatus}
	for _, m := range methods {
		d.OnFile.PayoutMethods = append(d.OnFile.PayoutMethods, PayoutMethod{ID: m.ID, Kind: m.Kind, HolderName: m.HolderName})
	}
	return d, nil
}

func itemOf(row db.DocumentItem, checks []db.DocumentCheck, checklist []db.DocumentChecklist) Item {
	item := Item{
		ID: row.ID, Kind: row.Kind, Title: kindWords[row.Kind], State: row.State, DocumentRef: row.VendorDocumentRef,
		VendorResult: row.VendorResult, ReceivedVia: row.ReceivedVia, AttachedBy: row.AttachedBy, AttachNote: row.AttachNote,
		DecidedBy: row.DecidedBy, RejectReason: row.RejectReason, Checklist: []CheckLine{}, History: []Answer{},
	}
	if row.VendorFindings != nil {
		_ = json.Unmarshal(row.VendorFindings, &item.VendorFindings)
	}
	if row.ReceivedAt.Valid {
		item.ReceivedAt = &row.ReceivedAt.Time
	}
	if row.DecidedAt.Valid {
		item.DecidedAt = &row.DecidedAt.Time
	}
	latest := map[string]*Answer{}
	for _, c := range checks {
		if c.ItemID != row.ID {
			continue
		}
		answer := Answer{ID: c.ID, Check: c.CheckName, Result: c.Result, Note: c.Note, VendorSaid: c.VendorSaid,
			Disagrees: c.Disagrees != nil && *c.Disagrees, CheckedBy: c.CheckedBy, CheckedAt: c.CheckedAt}
		item.History = append(item.History, answer)
		latest[c.CheckName] = &answer
	}
	for _, line := range checklist {
		if line.Kind != row.Kind {
			continue
		}
		item.Checklist = append(item.Checklist, CheckLine{
			Check: line.CheckName, Title: CheckTitles[line.CheckName], VendorSaid: vendorAnswer(row, line.CheckName), Latest: latest[line.CheckName],
		})
	}
	return item
}

func messageOf(m db.OutboundMessage) Message {
	out := Message{ID: m.ID, Kind: m.Kind, Template: m.Template, TemplateVersion: m.TemplateVersion, Subject: m.Subject,
		Body: m.Body, FinalBody: m.FinalBody, State: m.State, DraftedBy: m.DraftedBy, DraftedAt: m.DraftedAt,
		SentBy: m.SentBy, TicketID: m.HelpdeskTicketID, LastError: m.LastError, DiscardedBy: m.DiscardedBy}
	if m.SentAt.Valid {
		out.SentAt = &m.SentAt.Time
	}
	return out
}

// MessageOf is a message as the API returns it.
func MessageOf(m db.OutboundMessage) Message { return messageOf(m) }

// ItemOf is a document as the API returns it after a change, without its checklist.
func ItemOf(row db.DocumentItem) Item { return itemOf(row, nil, nil) }

// RecordView audits a person opening a document: who, which, when. The link itself is not kept.
func RecordView(ctx context.Context, q *db.Queries, requestID uuid.UUID, itemID int64, ref string, actor lifecycle.Actor) error {
	return lifecycle.Record(ctx, q, requestID, actor, domain.ActionDocumentViewed, map[string]any{"item_id": itemID, "document_ref": ref})
}
