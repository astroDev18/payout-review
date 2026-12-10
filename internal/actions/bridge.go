package actions

// The admin bridge: how account actions reach a real operator's admin. The operator exposes two
// endpoints, on its admin itself or on a thin bridge in front of it:
//
//	POST {base}/changes                 a Change; the Idempotency-Key header repeats its key
//	GET  {base}/accounts/{customer_id}  the Account as the admin shows it now
//
// Both take "Authorization: Bearer <token>". POST answers 200 with {"outcome", "account"}, the
// same key always getting the same answer. Anything else (another status, an outcome we don't
// know, an account for another customer) is an error: the change is retried, never assumed done.
// HTTPAdmin is our side; BridgeHandler is a reference server for the other side, which the tests
// and the demo run over the admin simulator.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Outcomes the bridge may answer with, and account statuses it may report.
var (
	BridgeOutcomes = []string{"applied", "already_in_state", "customer_closed"}
	AccountStates  = []string{"active", "restricted", "closed"}
)

const (
	bridgeTimeout  = 10 * time.Second
	maxBridgeReply = 64 << 10 // A reply bigger than this is not one we understand.
)

// NewAdmin builds the admin a setting names (config has checked it): the admin simulator, which
// is also returned for the demo console to drive, manual mode, or the bridge over HTTP.
func NewAdmin(kind, baseURL, token string, pool *pgxpool.Pool) (OperatorAdmin, *AdminSimulator, error) {
	switch kind {
	case "admin-simulator":
		sim := &AdminSimulator{Pool: pool}
		return sim, sim, nil
	case "manual":
		return Manual{}, nil, nil
	case "http":
		return &HTTPAdmin{BaseURL: baseURL, Token: token}, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown operator admin %q", kind)
}

// HTTPAdmin calls the operator's admin bridge.
type HTTPAdmin struct {
	BaseURL string // e.g. https://admin.operator.example/payout-review
	Token   string
	Client  *http.Client // Optional; a 10 s timeout otherwise.
}

func (h *HTTPAdmin) Name() string {
	if u, err := url.Parse(h.BaseURL); err == nil && u.Host != "" {
		return "http:" + u.Host
	}
	return "http"
}

func (h *HTTPAdmin) Mode() string { return "api" }

func (h *HTTPAdmin) Apply(ctx context.Context, change Change) (Applied, error) {
	body, err := json.Marshal(change)
	if err != nil {
		return Applied{}, err
	}
	raw, err := h.call(ctx, http.MethodPost, "/changes", body, change.IdempotencyKey)
	if err != nil {
		return Applied{}, err
	}
	var reply struct {
		Outcome string  `json:"outcome"`
		Account Account `json:"account"`
	}
	if err := strictJSON(raw, &reply); err != nil {
		return Applied{}, fmt.Errorf("admin bridge: unexpected response, not treated as success: %w", err)
	}
	if !slices.Contains(BridgeOutcomes, reply.Outcome) {
		return Applied{}, fmt.Errorf("admin bridge: unknown outcome %q, not treated as success", reply.Outcome)
	}
	if err := checkAccount(reply.Account, change.CustomerID); err != nil {
		return Applied{}, err
	}
	return Applied{Outcome: reply.Outcome, Account: reply.Account, Raw: raw}, nil
}

func (h *HTTPAdmin) Account(ctx context.Context, customerID string) (Account, error) {
	raw, err := h.call(ctx, http.MethodGet, "/accounts/"+url.PathEscape(customerID), nil, uuid.Nil)
	if err != nil {
		return Account{}, err
	}
	var account Account
	if err := strictJSON(raw, &account); err != nil {
		return Account{}, fmt.Errorf("admin bridge: unexpected account: %w", err)
	}
	return account, checkAccount(account, customerID)
}

func (h *HTTPAdmin) call(ctx context.Context, method, path string, body []byte, key uuid.UUID) (json.RawMessage, error) {
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: bridgeTimeout}
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+h.Token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key.String())
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("admin bridge: %w", err) // Includes timeouts: not known to have landed.
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxBridgeReply+1))
	if err != nil {
		return nil, fmt.Errorf("admin bridge: reading the reply: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("admin bridge: %s %s answered %d", method, path, response.StatusCode)
	}
	if len(raw) > maxBridgeReply {
		return nil, errors.New("admin bridge: reply too large")
	}
	return raw, nil
}

// strictJSON decodes one JSON object, refusing fields we don't know: a changed API must fail
// loudly, not be half-read.
func strictJSON(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if decoder.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

func checkAccount(a Account, customerID string) error {
	if a.CustomerID != customerID {
		return fmt.Errorf("admin bridge: answered for account %q, not %q", a.CustomerID, customerID)
	}
	if !slices.Contains(AccountStates, a.Status) {
		return fmt.Errorf("admin bridge: unknown account status %q", a.Status)
	}
	return nil
}

// BridgeHandler serves the bridge over any OperatorAdmin: a reference for the operator's side,
// and how the tests exercise HTTPAdmin end to end.
func BridgeHandler(admin OperatorAdmin, token string) http.Handler {
	want := sha256.Sum256([]byte("Bearer " + token))
	authorized := func(r *http.Request) bool {
		got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		return subtle.ConstantTimeCompare(got[:], want[:]) == 1
	}
	reply := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /changes", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var change Change
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&change); err != nil {
			http.Error(w, "bad change", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Idempotency-Key") != change.IdempotencyKey.String() {
			http.Error(w, "Idempotency-Key must repeat the change's key", http.StatusBadRequest)
			return
		}
		applied, err := admin.Apply(r.Context(), change)
		if err != nil {
			http.Error(w, "not applied", http.StatusBadGateway)
			return
		}
		reply(w, map[string]any{"outcome": applied.Outcome, "account": applied.Account})
	})
	mux.HandleFunc("GET /accounts/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		account, err := admin.Account(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(w, "no such account", http.StatusNotFound)
			return
		}
		reply(w, account)
	})
	return mux
}

// Conformance is one step of CheckAdmin.
type Conformance struct {
	Step   string `json:"step"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// CheckAdmin runs the guarantees the write-back worker relies on against a real admin's sandbox,
// on one sandbox account that starts active and ends active again. It stops at the first
// failure: later steps assume the earlier ones held.
func CheckAdmin(ctx context.Context, admin OperatorAdmin, customerID string) []Conformance {
	var out []Conformance
	step := func(name string, run func() error) bool {
		err := run()
		c := Conformance{Step: name, OK: err == nil}
		if err != nil {
			c.Detail = err.Error()
		}
		out = append(out, c)
		return err == nil
	}
	status := func(want string) error {
		account, err := admin.Account(ctx, customerID)
		if err != nil {
			return err
		}
		if account.Status != want {
			return fmt.Errorf("account is %q, want %q", account.Status, want)
		}
		return nil
	}
	change := func(action string) Change {
		return Change{IdempotencyKey: uuid.New(), ActionID: uuid.New(), CustomerID: customerID, Action: action}
	}
	expect := func(c Change, outcomes ...string) (Applied, error) {
		applied, err := admin.Apply(ctx, c)
		if err != nil {
			return applied, err
		}
		if !slices.Contains(outcomes, applied.Outcome) {
			return applied, fmt.Errorf("outcome %q, want one of %v", applied.Outcome, outcomes)
		}
		return applied, nil
	}

	restrict := change("restrict")
	var first Applied
	_ = step("reads the sandbox account, active", func() error { return status("active") }) &&
		step("restricts it", func() error {
			var err error
			first, err = expect(restrict, "applied")
			return err
		}) &&
		step("shows it restricted", func() error { return status("restricted") }) &&
		step("same key again: the first answer, applied once", func() error {
			_, err := expect(restrict, first.Outcome)
			return err
		}) &&
		step("a new key for the same change: already in state", func() error {
			_, err := expect(change("restrict"), "already_in_state")
			return err
		}) &&
		step("unrestricts it", func() error {
			_, err := expect(change("unrestrict"), "applied")
			return err
		}) &&
		step("shows it active again", func() error { return status("active") }) &&
		step("an unknown account is an error, not an invented one", func() error {
			if _, err := admin.Account(ctx, "admincheck-missing-"+uuid.NewString()[:8]); err == nil {
				return errors.New("the admin answered for an account that doesn't exist")
			}
			return nil
		})
	return out
}
