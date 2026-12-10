package trades

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/alerts"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/store"
)

// Notified counts one delivery pass.
type Notified struct {
	Sent, Failed int
}

// Deliver posts every due escalation notice through the Slack adapter. Each post happens outside
// any transaction; its answer is recorded in its own. A failure waits its backoff and is retried;
// the first failure of a notice is audited, and so is its delivery.
func Deliver(ctx context.Context, pool *pgxpool.Pool, poster alerts.Poster, now time.Time) (Notified, error) {
	var due []db.TradeNotification
	err := store.InTx(ctx, pool, func(q *db.Queries) error {
		var err error
		due, err = q.DueTradeNotifications(ctx, now)
		return err
	})
	if err != nil {
		return Notified{}, err
	}
	var out Notified
	for _, n := range due {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		postErr := poster.PostReply(call, n.Channel, "", n.Text) // A new message in the channel, not a thread reply.
		cancel()
		err := store.InTx(ctx, pool, func(q *db.Queries) error {
			current, err := q.GetTradeNotificationForUpdate(ctx, n.ID)
			if err != nil || current.SentAt.Valid {
				return err // Sent meanwhile by another pass.
			}
			if postErr != nil {
				out.Failed++
				message := postErr.Error()
				if len(message) > 500 {
					message = message[:500]
				}
				if err := q.RecordTradeNotificationFailed(ctx, db.RecordTradeNotificationFailedParams{
					ID: n.ID, NextAttemptAt: now.Add(alerts.Backoff(current.Attempts + 1)), LastError: &message,
				}); err != nil {
					return err
				}
				if current.Attempts > 0 {
					return nil
				}
				return lifecycle.Record(ctx, q, n.CaseID, Worker, domain.ActionEscalationNotifyFailed, map[string]any{"channel": n.Channel, "error": message})
			}
			out.Sent++
			if err := q.RecordTradeNotificationSent(ctx, db.RecordTradeNotificationSentParams{ID: n.ID, SentAt: pgtype.Timestamptz{Time: now, Valid: true}}); err != nil {
				return err
			}
			return lifecycle.Record(ctx, q, n.CaseID, Worker, domain.ActionEscalationNotified, map[string]any{"channel": n.Channel, "attempts": current.Attempts + 1})
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
