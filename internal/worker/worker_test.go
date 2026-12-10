package worker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A deploy mid-pass: the loop stops starting passes, but the one in flight runs to the end on a
// context shutdown doesn't cancel.
func TestShutdownFinishesThePassInFlight(t *testing.T) {
	stop, cancel := context.WithCancel(context.Background())
	var g Group
	started := make(chan struct{})
	var finished, canceledMidPass atomic.Bool
	kick := make(chan struct{}, 1)
	kick <- struct{}{}
	g.Go(stop, "test", time.Hour, kick, func(ctx context.Context) error {
		close(started)
		select {
		case <-time.After(200 * time.Millisecond):
			finished.Store(true)
		case <-ctx.Done():
			canceledMidPass.Store(true)
		}
		return nil
	})
	<-started
	cancel() // Shutdown arrives mid-pass.
	if !g.Wait(5 * time.Second) {
		t.Fatal("the group never finished")
	}
	if !finished.Load() || canceledMidPass.Load() {
		t.Fatalf("the pass in flight was cut off (finished %v, canceled %v)", finished.Load(), canceledMidPass.Load())
	}
}

// A loop whose passes keep failing goes stale; one that succeeds stays fresh.
func TestAStuckWorkerShowsAsStale(t *testing.T) {
	var g Group
	stop, cancel := context.WithCancel(context.Background())
	g.Go(stop, "good", 10*time.Millisecond, nil, func(context.Context) error { return nil })
	g.Go(stop, "bad", 10*time.Millisecond, nil, func(context.Context) error { return errorString("down") })
	time.Sleep(60 * time.Millisecond)
	cancel()
	g.Wait(time.Second)
	for _, s := range g.Health(time.Now().Add(2*PassTimeout + time.Second)) {
		if s.Name == "good" && s.LastGood == nil {
			t.Fatal("good worker never recorded a pass")
		}
		if s.Name == "bad" && (!s.Stale || s.LastError != "down") {
			t.Fatalf("bad worker %+v", s)
		}
	}
}
