package actions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/actions"
	"payoutreview/internal/testkit"
)

const bridgeToken = "bridge-token-for-tests-only-0123456789"

func passes(t *testing.T, name string, steps []actions.Conformance) {
	t.Helper()
	if len(steps) != 8 {
		t.Errorf("%s: %d steps ran, want all 8: %+v", name, len(steps), steps)
	}
	for _, step := range steps {
		if !step.OK {
			t.Errorf("%s: %q failed: %s", name, step.Step, step.Detail)
		}
	}
}

// The guarantees the write-back worker relies on hold for the simulator, and for the HTTP
// adapter talking to the reference bridge in front of it: what a real admin must also pass.
func TestTheAdminBridgeKeepsTheWriteBackGuarantees(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	env.CleanCustomer("c2")
	passes(t, "simulator", actions.CheckAdmin(context.Background(), env.AdminSim, "c1"))

	server := httptest.NewServer(actions.BridgeHandler(env.AdminSim, bridgeToken))
	defer server.Close()
	admin := &actions.HTTPAdmin{BaseURL: server.URL, Token: bridgeToken}
	passes(t, "http bridge", actions.CheckAdmin(context.Background(), admin, "c2"))

	// The wrong token is refused by the bridge, and that is an error, never a success.
	wrong := &actions.HTTPAdmin{BaseURL: server.URL, Token: "not-the-token-not-the-token-not-the"}
	if _, err := wrong.Account(context.Background(), "c2"); err == nil {
		t.Fatal("a refused token read the account")
	}
}

// Only a 200 with a known outcome, for the account asked about, counts as applied. Everything
// else is an error, so the worker retries it or opens a write-back-failed case.
func TestTheHTTPAdminTrustsOnlyAKnownAnswer(t *testing.T) {
	change := actions.Change{IdempotencyKey: uuid.New(), ActionID: uuid.New(), CustomerID: "c1", Action: "restrict"}
	good := `{"outcome":"applied","account":{"customer_id":"c1","status":"restricted","flags":[],"voided_bonuses":[]}}`
	cases := map[string]struct {
		status int
		body   string
		delay  time.Duration
	}{
		"server error":       {500, good, 0},
		"accepted, not done": {202, good, 0},
		"unknown outcome":    {200, strings.Replace(good, `"applied"`, `"queued"`, 1), 0},
		"changed shape":      {200, `{"v2_result":"ok"}`, 0},
		"extra field":        {200, strings.Replace(good, `"outcome"`, `"v2":true,"outcome"`, 1), 0},
		"another account":    {200, strings.Replace(good, `"c1"`, `"c9"`, 1), 0},
		"unknown status":     {200, strings.Replace(good, `"restricted"`, `"frozen"`, 1), 0},
		"not JSON":           {200, `<html>ok</html>`, 0},
		"too slow":           {200, good, 300 * time.Millisecond},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(c.delay)
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer server.Close()
			admin := &actions.HTTPAdmin{BaseURL: server.URL, Token: bridgeToken, Client: &http.Client{Timeout: 100 * time.Millisecond}}
			if applied, err := admin.Apply(context.Background(), change); err == nil {
				t.Fatalf("treated as %q", applied.Outcome)
			}
		})
	}

	// And the good answer is taken, with what was sent checked on the way.
	var got *http.Request
	var sent actions.Change
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_, _ = w.Write([]byte(good))
	}))
	defer server.Close()
	admin := &actions.HTTPAdmin{BaseURL: server.URL + "/", Token: bridgeToken}
	applied, err := admin.Apply(context.Background(), change)
	if err != nil || applied.Outcome != "applied" || applied.Account.Status != "restricted" || string(applied.Raw) != good {
		t.Fatalf("good answer: %+v %v", applied, err)
	}
	if got.URL.Path != "/changes" || got.Header.Get("Authorization") != "Bearer "+bridgeToken ||
		got.Header.Get("Idempotency-Key") != change.IdempotencyKey.String() || sent != change {
		t.Fatalf("request: %s %v %+v", got.URL.Path, got.Header, sent)
	}
}
