package documents

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/db"
	"payoutreview/internal/store"
)

// Outgoing is one message to a customer, as the helpdesk receives it.
type Outgoing struct {
	IdempotencyKey uuid.UUID // Same key, one ticket: pressing send twice never sends twice.
	CustomerID     string
	Subject        string
	Body           string
}

// Helpdesk is the operator's customer-messaging system (Zendesk or equivalent). It's called only
// when a person presses send.
type Helpdesk interface {
	Name() string
	Send(ctx context.Context, m Outgoing) (ticketID string, err error)
}

// HelpdeskSimulator is the demo's Zendesk: tickets in sim_helpdesk_tickets, apart from ours.
type HelpdeskSimulator struct {
	Pool *pgxpool.Pool
	Now  func() time.Time

	mu   sync.Mutex
	down bool
}

func (h *HelpdeskSimulator) Name() string { return "zendesk-simulator" }

func (h *HelpdeskSimulator) SetDown(down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.down = down
}

func (h *HelpdeskSimulator) Down() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.down
}

func (h *HelpdeskSimulator) Send(ctx context.Context, m Outgoing) (string, error) {
	if h.Down() {
		return "", errors.New("zendesk: 503 service unavailable")
	}
	var ticket string
	err := store.InTx(ctx, h.Pool, func(q *db.Queries) error {
		seen, err := store.Optional(q.SimHelpdeskTicketByKey(ctx, m.IdempotencyKey))
		if err != nil || seen != nil {
			if seen != nil {
				ticket = seen.TicketID
			}
			return err
		}
		ticket = fmt.Sprintf("ZD-%s", uuid.NewString()[:8])
		now := time.Now().UTC()
		if h.Now != nil {
			now = h.Now()
		}
		return q.SimHelpdeskInsertTicket(ctx, db.SimHelpdeskInsertTicketParams{
			TicketID: ticket, IdempotencyKey: m.IdempotencyKey, CustomerID: m.CustomerID, Subject: m.Subject, Body: m.Body, CreatedAt: now,
		})
	})
	return ticket, err
}
