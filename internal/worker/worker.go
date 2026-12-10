// Package worker runs the background loops (write-backs, documents, Slack, trade notices, the
// agent, the audit export) so that a deploy mid-pass finishes the pass instead of cutting it off.
package worker

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// PassTimeout bounds one pass, so shutdown never waits forever on a stuck outside call.
const PassTimeout = 2 * time.Minute

// Group is a set of loops that stop starting new passes when asked, and finish the one in flight.
// It remembers each loop's last good pass, so a monitor can tell a stuck worker from a quiet one.
type Group struct {
	wg     sync.WaitGroup
	mu     sync.Mutex
	status map[string]*Status
}

// Status is one loop's health: when it last finished a pass without an error.
type Status struct {
	Name      string        `json:"name"`
	Every     time.Duration `json:"-"`
	Started   time.Time     `json:"-"`
	LastGood  *time.Time    `json:"last_good_pass"`
	LastError string        `json:"-"` // Logged and alerted; never served publicly.
	Stale     bool          `json:"stale"`
}

// StaleAfter is how many missed intervals (and at least two pass timeouts) make a loop stale.
const StaleAfter = 10

func (g *Group) record(name string, every time.Duration, at time.Time, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.status == nil {
		g.status = map[string]*Status{}
	}
	s := g.status[name]
	if s == nil {
		s = &Status{Name: name, Every: every, Started: at}
		g.status[name] = s
	}
	if err == nil {
		t := at
		s.LastGood, s.LastError = &t, ""
	} else if err != errStarted {
		s.LastError = err.Error()
	}
}

var errStarted = errorString("started")

type errorString string

func (e errorString) Error() string { return string(e) }

// Health is every loop's status as of now; stale ones haven't had a good pass for too long.
func (g *Group) Health(now time.Time) []Status {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Status, 0, len(g.status))
	for _, s := range g.status {
		limit := max(StaleAfter*s.Every, 2*PassTimeout)
		since := s.Started
		if s.LastGood != nil {
			since = *s.LastGood
		}
		c := *s
		c.Stale = now.Sub(since) > limit
		out = append(out, c)
	}
	return out
}

// Go runs pass every interval, and at once when kicked (kick may be nil), until stop is done.
// A pass runs on a context that stop does not cancel: shutdown lets it finish.
func (g *Group) Go(stop context.Context, name string, every time.Duration, kick <-chan struct{}, pass func(ctx context.Context) error) {
	g.wg.Add(1)
	g.record(name, every, time.Now(), errStarted)
	go func() {
		defer g.wg.Done()
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-stop.Done():
				return
			case <-ticker.C:
			case <-kick:
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(stop), PassTimeout)
			err := pass(ctx)
			if err != nil {
				slog.Error("worker pass failed", "worker", name, "error", err)
			}
			g.record(name, every, time.Now(), err)
			cancel()
		}
	}()
}

// Wait waits for every loop's last pass, up to timeout. It reports whether they all finished.
func (g *Group) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}
