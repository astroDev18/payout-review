// Package demo serves a local console for showing the service to people: /demo/. It is off
// unless DEMO_MODE=1, because it mints tokens for any user and signs provider callbacks.
// Every number on the page comes from the real API; the console only calls it.
package demo

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"payoutreview/internal/actions"
	"payoutreview/internal/alerts"
	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/documents"
	"payoutreview/internal/processor"
	"payoutreview/internal/provider"
)

//go:embed static
var static embed.FS

type Options struct {
	Pool           *pgxpool.Pool
	TokenSecret    []byte
	ProviderSecret []byte
	API            http.Handler            // The real API; signed provider callbacks are replayed into it.
	ProcessorKeys  map[string][][]byte     // Each adapter's keys, newest first; the provider secret otherwise.
	GeneratorURL   string                  // The synthetic-data generator, which alone knows the labels.
	AdminSim       *actions.AdminSimulator // The simulated operator admin, when it's the adapter in use.
	// The simulated Slack workspace, its signing secret, and the alert webhook keys.
	Slack       *alerts.Simulator
	SlackSecret []byte
	AlertKeys   [][]byte
	// The simulated KYC vendor and helpdesk, and the document worker to nudge after a change.
	KYC       *documents.VendorSimulator
	Helpdesk  *documents.HelpdeskSimulator
	Documents *documents.Runner
}

// generatorClient waits long enough for a whole batch to be generated, submitted and scored.
var generatorClient = &http.Client{Timeout: 3 * time.Minute}

// Handler serves the console and the three helpers it needs. Mount it at /demo/.
func Handler(o Options) http.Handler {
	slog.Warn("DEMO MODE: /demo/ can mint tokens for any user. Never enable this in production.")
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err) // The embedded directory is part of the binary; missing means a broken build.
	}
	mux := http.NewServeMux()
	mux.Handle("GET /demo/", noCache(http.StripPrefix("/demo/", http.FileServerFS(files))))
	mux.HandleFunc("GET /demo/token", o.token)
	mux.HandleFunc("POST /demo/provider-events", o.providerEvent)
	mux.HandleFunc("POST /demo/processor-events", o.processorEvent)
	mux.HandleFunc("GET /demo/eval.json", o.forward(http.MethodGet, "/batches/current"))
	mux.HandleFunc("POST /demo/batches", o.forward(http.MethodPost, "/batches"))
	o.adminSimRoutes(mux)
	o.alertRoutes(mux)
	o.documentRoutes(mux)
	mux.HandleFunc("POST /demo/trades", o.playTrades)
	return mux
}

// token stands in for the identity service: a one-hour token for any user on file.
func (o Options) token(w http.ResponseWriter, r *http.Request) {
	user, err := db.New(o.Pool).GetUser(r.Context(), r.URL.Query().Get("user"))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	token, err := auth.IssueToken(o.TokenSecret, user.ID, user.Role, time.Hour, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": token, "role": string(user.Role)})
}

type simulatedEvent struct {
	EventID      string `json:"event_id"` // Optional: resend an earlier one to show deduplication.
	WithdrawalID string `json:"withdrawal_id"`
	Status       string `json:"status"`
}

// providerEvent plays the payment provider: it signs a callback with the shared secret and sends
// it through the real /provider/events handler, so nothing is shortcut.
func (o Options) providerEvent(w http.ResponseWriter, r *http.Request) {
	var simulated simulatedEvent
	if err := json.NewDecoder(r.Body).Decode(&simulated); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	if simulated.EventID == "" {
		simulated.EventID = "demo-" + uuid.NewString()[:8]
	}
	var failureCode *string
	if simulated.Status == "failed" {
		code := "account_closed"
		failureCode = &code
	}
	body, err := json.Marshal(provider.Event{
		EventID:      simulated.EventID,
		WithdrawalID: simulated.WithdrawalID,
		Status:       simulated.Status,
		FailureCode:  failureCode,
		OccurredAt:   time.Now().UTC(),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	callback := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "/provider/events", strings.NewReader(string(body)))
	callback.Header.Set(provider.SignatureHeader, provider.Sign(o.ProviderSecret, body))
	recorded := httptest.NewRecorder()
	o.API.ServeHTTP(recorded, callback)

	writeJSON(w, recorded.Code, map[string]any{
		"sent":     json.RawMessage(body),
		"status":   recorded.Code,
		"response": json.RawMessage(recorded.Body.Bytes()),
	})
}

// forward relays one fixed call to the generator. The path is ours, never the browser's.
func (o Options) forward(method, path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o.GeneratorURL == "" {
			http.Error(w, "no generator configured (DEMO_GENERATOR_URL)", http.StatusNotFound)
			return
		}
		request, err := http.NewRequestWithContext(r.Context(), method, o.GeneratorURL+path, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		response, err := generatorClient.Do(request)
		if err != nil {
			http.Error(w, "generator unavailable: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}
}

// noCache makes a browser fetch the console fresh, so a demo never shows a stale page.
func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type playedProcessorEvent struct {
	Adapter       string `json:"adapter"`
	Kind          string `json:"kind"`    // deposit or payout
	Meaning       string `json:"meaning"` // e.g. deposit_charged_back; "unknown" sends a word no map has
	Reference     string `json:"reference"`
	TransactionID string `json:"transaction_id"`
	ItemID        string `json:"item_id"`
	AmountCents   int64  `json:"amount_cents"`
}

// unknownWord is what the demo sends to show a status nobody has mapped.
const unknownWord = "UNDER_INVESTIGATION"

// processorEvent plays a processor: it writes the event in that processor's own format, signs it
// with that processor's scheme, and sends it through the real /processors/{adapter}/events.
func (o Options) processorEvent(w http.ResponseWriter, r *http.Request) {
	var played playedProcessorEvent
	if err := json.NewDecoder(r.Body).Decode(&played); err != nil {
		http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
		return
	}
	adapter, err := processor.Lookup(played.Adapter)
	if err != nil {
		http.Error(w, "unknown adapter", http.StatusNotFound)
		return
	}
	kind := processor.Kind(played.Kind)
	word := unknownWord
	if played.Meaning != "unknown" {
		word = ""
		for candidate, meaning := range adapter.BuiltIn()[kind] {
			if string(meaning) == played.Meaning {
				word = candidate
			}
		}
		if word == "" {
			http.Error(w, played.Adapter+" has no word for "+played.Meaning, http.StatusUnprocessableEntity)
			return
		}
	}
	item := processor.Item{
		EventID: "demo-" + uuid.NewString()[:8], Kind: kind, ItemRef: played.ItemID,
		TransactionID: played.TransactionID, Reference: played.Reference, Status: strings.ToUpper(word),
		AmountCents: played.AmountCents, OccurredAt: time.Now().UTC(),
	}
	if played.Adapter != "simulator" {
		item.Status = word // Only the simulator shouts; the others send lower case, as their docs do.
	}
	if item.ItemRef == "" {
		item.ItemRef = "demo-" + uuid.NewString()[:8]
	}
	key := o.ProviderSecret
	if keys := o.ProcessorKeys[played.Adapter]; len(keys) > 0 {
		key = keys[0]
	}
	body, header, err := adapter.Build(item, key, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	event := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "/processors/"+played.Adapter+"/events", strings.NewReader(string(body)))
	for name, values := range header {
		for _, value := range values {
			event.Header.Add(name, value)
		}
	}
	recorded := httptest.NewRecorder()
	o.API.ServeHTTP(recorded, event)
	writeJSON(w, recorded.Code, map[string]any{
		"sent": string(body), "headers": header, "status": recorded.Code,
		"response": json.RawMessage(recorded.Body.Bytes()),
	})
}

// adminSimRoutes are the simulated operator admin's controls: make it misbehave, close or change an
// account behind our back, and run the account reconcile now instead of on the hour.
func (o Options) adminSimRoutes(mux *http.ServeMux) {
	if o.AdminSim == nil {
		return
	}
	mux.HandleFunc("GET /demo/admin-sim", func(w http.ResponseWriter, r *http.Request) {
		accounts, err := db.New(o.Pool).SimAdminAccounts(r.Context(), 50)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// The simulated admin's accounts, as the console shows them.
		type account struct {
			CustomerID string          `json:"customer_id"`
			Status     string          `json:"status"`
			Flags      []string        `json:"flags"`
			Notes      json.RawMessage `json:"notes"`
			UpdatedAt  time.Time       `json:"updated_at"`
		}
		out := make([]account, 0, len(accounts))
		for _, a := range accounts {
			out = append(out, account{CustomerID: a.CustomerID, Status: a.Status, Flags: a.Flags, Notes: a.Notes, UpdatedAt: a.UpdatedAt})
		}
		writeJSON(w, http.StatusOK, map[string]any{"fault": o.AdminSim.Fault(), "faults": actions.Faults, "accounts": out})
	})
	mux.HandleFunc("POST /demo/admin-sim/fault", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Fault actions.Fault `json:"fault"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusUnprocessableEntity)
			return
		}
		if err := o.AdminSim.SetFault(body.Fault); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"fault": o.AdminSim.Fault()})
	})
	mux.HandleFunc("POST /demo/admin-sim/accounts/{id}/close", func(w http.ResponseWriter, r *http.Request) {
		if err := o.AdminSim.Close(r.Context(), r.PathValue("id")); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"closed": r.PathValue("id")})
	})
	mux.HandleFunc("POST /demo/admin-sim/accounts/{id}/drift", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (body.Status != "active" && body.Status != "restricted") {
			http.Error(w, `{"status": "active" | "restricted"}`, http.StatusUnprocessableEntity)
			return
		}
		if err := o.AdminSim.Drift(r.Context(), r.PathValue("id"), body.Status); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"customer_id": r.PathValue("id"), "status": body.Status})
	})
	mux.HandleFunc("POST /demo/admin-sim/reconcile", func(w http.ResponseWriter, r *http.Request) {
		result, err := actions.Reconcile(r.Context(), o.Pool, o.AdminSim, time.Now().UTC())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, result)
	})
}
