package alerting

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// An error is posted once per window, with only the allowed fields; info lines never are.
func TestErrorsArePostedOnceAndWithoutEvidence(t *testing.T) {
	var mu sync.Mutex
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		got = append(got, body["text"])
		mu.Unlock()
	}))
	defer server.Close()
	log := slog.New(New(slog.NewTextHandler(io.Discard, nil), server.URL, "api"))
	log.Info("fine")
	log.Error("worker pass failed", "worker", "write-backs", "error", "timeout", "customer_name", "Jane Doe")
	log.Error("worker pass failed", "worker", "write-backs", "error", "timeout")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("%d alerts, want 1: %v", len(got), got)
	}
	if !strings.Contains(got[0], "worker=write-backs") || strings.Contains(got[0], "Jane") {
		t.Fatalf("alert %q", got[0])
	}
}
