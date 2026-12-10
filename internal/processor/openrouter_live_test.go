package processor

import (
	"context"
	"os"
	"testing"
)

// Runs only with OPENROUTER_API_KEY set: one real call, to check the request shape against the
// API. Normal runs and CI skip it, so they never spend anything.
func TestOpenRouterLive(t *testing.T) {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Skip("no OPENROUTER_API_KEY")
	}
	evidence := Evidence{Adapter: "simulator", Word: "held_x"}
	draft, err := NewOpenRouterSummarizer(key, os.Getenv("OPENROUTER_MODEL")).Summarize(context.Background(), evidence)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", Checked(draft, evidence))
}
