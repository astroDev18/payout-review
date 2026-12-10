package documents

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Send is a person pressing send, optionally with the draft edited.
type Send struct {
	Body *string `json:"body"` // The text to send; the draft as written when absent.
}

// StartSend records who pressed send and the exact text, before the helpdesk is called. The call
// happens after this commits; FinishSend records its answer. Pressing again after a failure, or
// after a crash mid-send, reuses the idempotency key, so the customer gets one message.
func (e Env) StartSend(ctx context.Context, messageID uuid.UUID, s Send) (Outgoing, error) {
	if !isPerson(e.Role) {
		return Outgoing{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_send", Message: "Reviewers, ops and compliance send messages."})
	}
	m, err := store.Optional(e.Q.GetOutboundMessageForUpdate(ctx, messageID))
	if err != nil {
		return Outgoing{}, err
	}
	if m == nil {
		return Outgoing{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No message with this ID."})
	}
	switch m.State {
	case "draft", "failed", "sending":
	default:
		return Outgoing{}, domain.Conflict(domain.Problem{Field: "id", Code: "already_" + m.State, Message: "This message is " + m.State + "."})
	}
	body := m.Body
	if s.Body != nil {
		body = strings.TrimSpace(*s.Body)
	}
	if body == "" || len(body) > 5000 {
		return Outgoing{}, domain.Invalid(domain.Problem{Field: "body", Code: "body_required", Message: "A message of up to 5,000 characters."})
	}
	if m.State == "sending" && m.FinalBody != nil && *m.FinalBody != body {
		return Outgoing{}, domain.Conflict(domain.Problem{Field: "body", Code: "send_in_progress",
			Message: "This message may already have gone with its earlier text; send it again unchanged to finish."})
	}
	err = e.Q.StartSendingMessage(ctx, db.StartSendingMessageParams{ID: m.ID, SentBy: &e.Actor.ID, FinalBody: &body})
	if err != nil {
		return Outgoing{}, err
	}
	return Outgoing{IdempotencyKey: m.IdempotencyKey, CustomerID: m.CustomerID, Subject: m.Subject, Body: body}, nil
}

// FinishSend records the helpdesk's answer to a send.
func (e Env) FinishSend(ctx context.Context, messageID uuid.UUID, ticket string, sendErr error) (db.OutboundMessage, error) {
	m, err := e.Q.GetOutboundMessageForUpdate(ctx, messageID)
	if err != nil {
		return db.OutboundMessage{}, err
	}
	if m.State != "sending" {
		return m, nil // Settled meanwhile.
	}
	details := map[string]any{"message_id": m.ID, "kind": m.Kind, "edited": m.FinalBody != nil && *m.FinalBody != m.Body}
	if sendErr != nil {
		message := sendErr.Error()
		if len(message) > 500 {
			message = message[:500]
		}
		if err := e.Q.RecordMessageFailed(ctx, db.RecordMessageFailedParams{ID: m.ID, LastError: &message}); err != nil {
			return db.OutboundMessage{}, err
		}
		details["error"] = message
		m.State, m.LastError = "failed", &message
		return m, lifecycle.Record(ctx, e.Q, m.CaseID, e.Actor, domain.ActionMessageSendFailed, details)
	}
	err = e.Q.RecordMessageSent(ctx, db.RecordMessageSentParams{ID: m.ID, SentAt: pgtype.Timestamptz{Time: e.Now, Valid: true}, HelpdeskTicketID: &ticket})
	if err != nil {
		return db.OutboundMessage{}, err
	}
	details["ticket_id"] = ticket
	m.State, m.HelpdeskTicketID = "sent", &ticket
	return m, lifecycle.Record(ctx, e.Q, m.CaseID, e.Actor, domain.ActionMessageSent, details)
}

// Discard drops a draft nobody will send, with a note.
func (e Env) Discard(ctx context.Context, messageID uuid.UUID, note string) (db.OutboundMessage, error) {
	if !isPerson(e.Role) {
		return db.OutboundMessage{}, domain.Forbidden(domain.Problem{Field: "role", Code: "cannot_send", Message: "Reviewers, ops and compliance handle messages."})
	}
	note = strings.TrimSpace(note)
	if note == "" || len(note) > 2000 {
		return db.OutboundMessage{}, domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say why it won't be sent."})
	}
	m, err := store.Optional(e.Q.GetOutboundMessageForUpdate(ctx, messageID))
	if err != nil {
		return db.OutboundMessage{}, err
	}
	if m == nil {
		return db.OutboundMessage{}, domain.NotFound(domain.Problem{Field: "id", Code: "not_found", Message: "No message with this ID."})
	}
	if m.State != "draft" && m.State != "failed" {
		return db.OutboundMessage{}, domain.Conflict(domain.Problem{Field: "id", Code: "not_a_draft", Message: "Only an unsent draft is discarded."})
	}
	if err := e.Q.DiscardMessage(ctx, db.DiscardMessageParams{ID: m.ID, DiscardedBy: &e.Actor.ID}); err != nil {
		return db.OutboundMessage{}, err
	}
	m.State = "discarded"
	return *m, lifecycle.Record(ctx, e.Q, m.CaseID, e.Actor, domain.ActionMessageDiscarded, map[string]any{"message_id": m.ID, "note": note})
}
