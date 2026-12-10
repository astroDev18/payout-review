package demo_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"payoutreview/internal/demo"
	"payoutreview/internal/testkit"
)

func console(env *testkit.Env, generatorURL string) http.Handler {
	return demo.Handler(demo.Options{
		Pool: env.Pool, TokenSecret: testkit.TokenSecret, ProviderSecret: testkit.ProviderSecret,
		API: env.Server.Config.Handler, GeneratorURL: generatorURL,
	})
}

func serve(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
	return recorder
}

func TestTheConsolePageIsServed(t *testing.T) {
	env := testkit.New(t)
	response := serve(console(env, ""), http.MethodGet, "/demo/", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Payout Review") {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
}

func TestDemoTokensWorkOnTheRealAPI(t *testing.T) {
	env := testkit.New(t)
	response := serve(console(env, ""), http.MethodGet, "/demo/token?user=reviewer-1", "")
	var body struct{ Token string }
	_ = json.Unmarshal(response.Body.Bytes(), &body)

	request, _ := http.NewRequest(http.MethodGet, env.Server.URL+"/reviewer/queue", nil)
	request.Header.Set("Authorization", "Bearer "+body.Token)
	queue, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	queue.Body.Close()
	if queue.StatusCode != http.StatusOK {
		t.Fatalf("demo token on the real API: %d", queue.StatusCode)
	}
	if missing := serve(console(env, ""), http.MethodGet, "/demo/token?user=nobody", ""); missing.Code != http.StatusNotFound {
		t.Fatalf("token for an unknown user: %d", missing.Code)
	}
}

// The simulated provider goes through the real, signature-checked callback endpoint.
func TestSimulatedProviderEventsGoThroughTheRealCallback(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	response := serve(console(env, ""), http.MethodPost, "/demo/provider-events", `{"withdrawal_id":"`+id+`","status":"paid"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"outcome":"applied"`) {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	if status := env.Status(id); status != "paid" {
		t.Fatalf("status = %s, want paid", status)
	}
}

func TestTheConsoleRelaysOnlyFixedCallsToTheGenerator(t *testing.T) {
	env := testkit.New(t)
	var calls []string
	generator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{"batch":"b1234"}`))
	}))
	defer generator.Close()

	report := serve(console(env, generator.URL), http.MethodGet, "/demo/eval.json", "")
	batch := serve(console(env, generator.URL), http.MethodPost, "/demo/batches", "")
	if report.Code != http.StatusOK || batch.Code != http.StatusOK || !strings.Contains(report.Body.String(), "b1234") {
		t.Fatalf("report %d, batch %d", report.Code, batch.Code)
	}
	if strings.Join(calls, ", ") != "GET /batches/current, POST /batches" {
		t.Fatalf("generator saw %v", calls)
	}
	if none := serve(console(env, ""), http.MethodGet, "/demo/eval.json", ""); none.Code != http.StatusNotFound {
		t.Fatalf("without a generator: %d", none.Code)
	}
}

// Playing a processor writes its own format, signs it its own way, and goes through the real
// /processors/{adapter}/events; a word the adapter lacks is refused, not invented.
func TestPlayedProcessorEventsGoThroughTheRealRoute(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	response := serve(console(env, ""), http.MethodPost, "/demo/processor-events",
		`{"adapter":"generic","kind":"deposit","meaning":"deposit_charged_back","reference":"c1-deposit-3","item_id":"cb-1","amount_cents":50000}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"outcome":"applied"`) {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM processor_cases WHERE kind = 'chargeback'`); n != int64(1) {
		t.Fatalf("%v chargeback cases", n)
	}
	missing := serve(console(env, ""), http.MethodPost, "/demo/processor-events",
		`{"adapter":"aeropay_example","kind":"deposit","meaning":"deposit_charged_back","reference":"c1-deposit-3"}`)
	if missing.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a word the adapter lacks: %d", missing.Code)
	}
}
