// Package alerting pages a person when the service logs an error: each error-level log line is
// also posted to a webhook (a Slack incoming webhook, or a pager's generic webhook). Only the
// message, the trace ID and the error text are sent, never a case's evidence, and one message is
// sent at most once per window so a failing worker doesn't flood the channel.
package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Window is how long one message is muted after it is sent.
const Window = 5 * time.Minute

// sentFields are the only attributes copied into an alert.
var sentFields = map[string]bool{"error": true, "trace_id": true, "worker": true, "name": true, "status": true}

// Handler wraps a slog handler: everything goes to next; errors also go to the webhook.
type Handler struct {
	next    slog.Handler
	url     string
	service string
	client  *http.Client
	mu      *sync.Mutex
	lastAt  map[string]time.Time
	attrs   []slog.Attr
}

func New(next slog.Handler, webhookURL, service string) *Handler {
	return &Handler{next: next, url: webhookURL, service: service, client: &http.Client{Timeout: 5 * time.Second},
		mu: &sync.Mutex{}, lastAt: map[string]time.Time{}}
}

func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	err := h.next.Handle(ctx, r)
	if r.Level >= slog.LevelError && h.url != "" && h.due(r.Message, r.Time) {
		text := fmt.Sprintf("[%s] %s", h.service, r.Message)
		add := func(a slog.Attr) bool {
			if sentFields[a.Key] {
				text += fmt.Sprintf(" · %s=%v", a.Key, a.Value.Any())
			}
			return true
		}
		for _, a := range h.attrs {
			add(a)
		}
		r.Attrs(add)
		go h.post(text) // Never holds up the request that logged it.
	}
	return err
}

func (h *Handler) due(message string, at time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if last, ok := h.lastAt[message]; ok && at.Sub(last) < Window {
		return false
	}
	h.lastAt[message] = at
	return true
}

func (h *Handler) post(text string) {
	body, _ := json.Marshal(map[string]string{"text": text})
	resp, err := h.client.Post(h.url, "application/json", bytes.NewReader(body))
	if err != nil {
		return // The log line itself still went out; an alert can't alert on itself.
	}
	_ = resp.Body.Close()
}

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.next = h.next.WithAttrs(attrs)
	c.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	c := *h
	c.next = h.next.WithGroup(name)
	return &c
}
