package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"payoutreview/internal/actions"
	"payoutreview/internal/testkit"
)

// An approved action reaches a real admin the same way it reaches the simulator: over the
// bridge, written back only after approval, with the admin's answer kept as proof.
func TestWriteBacksReachTheOperatorsAdminOverTheBridge(t *testing.T) {
	const token = "bridge-token-for-tests-only-0123456789"
	var bridge http.Handler = http.NotFoundHandler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { bridge.ServeHTTP(w, r) }))
	defer server.Close()
	env := testkit.New(t, testkit.Options{Admin: &actions.HTTPAdmin{BaseURL: server.URL, Token: token}})
	bridge = actions.BridgeHandler(env.AdminSim, token) // The operator's side, here over the simulator.

	c := env.CleanCustomer("c1")
	_, id := restrictFrom(env, c)
	if response := approve(env, testkit.Reviewer2, id, ""); response.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", response.Status, response.Body)
	}
	if done := env.DeliverWriteBacks(); done.Applied != 1 {
		t.Fatalf("delivered %+v", done)
	}
	if account := simAccount(env, "c1"); account.Status != "restricted" {
		t.Fatalf("admin after write-back %v", account)
	}
	a := action(env, testkit.Reviewer2, id)
	if a["status"] != "applied" || a["write_back"].(map[string]any)["response"] == nil {
		t.Fatalf("after write-back %v", a)
	}

	// The bridge goes away: the next action is retried, never assumed done.
	bridge = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	c2 := env.CleanCustomer("c2")
	_, id2 := restrictFrom(env, c2)
	approve(env, testkit.Reviewer2, id2, "")
	if done := env.DeliverWriteBacks(); done.Applied != 0 || done.Retrying != 1 {
		t.Fatalf("with the bridge down: %+v", done)
	}
	if a := action(env, testkit.Reviewer2, id2); a["applied"] != false {
		t.Fatalf("assumed applied while the admin was down: %v", a)
	}
}

// With no KYC vendor connected (a pilot before its own), asking for documents is refused with a
// reason instead of queueing a request nobody will ever receive.
func TestDocumentRequestsAreRefusedWithoutAVendor(t *testing.T) {
	env := testkit.New(t, testkit.Options{NoDocuments: true})
	c := env.CleanCustomer("c1")
	from := env.Withdraw(c, 5000)["id"].(string)
	r := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+from+"/document-requests", map[string]any{
		"documents": []string{"photo_id"}, "reason_code": "restriction_review", "deadline_days": 7,
		"reason": "Needs ID.",
	})
	if r.Status != http.StatusServiceUnavailable || !slices.Contains(r.ErrorCodes(t), "no_vendor") {
		t.Fatalf("without a vendor: %d %s", r.Status, r.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM document_requests`); n != int64(0) {
		t.Fatalf("%v requests stored", n)
	}
}

// The integrations page names every partner, says which are simulated or off, and calls a feed
// quiet once it stops sending.
func TestTheIntegrationsPageShowsEachPartner(t *testing.T) {
	env := testkit.New(t, testkit.Options{NoDocuments: true})
	page := func() map[string]map[string]any {
		t.Helper()
		r := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/integrations", nil)
		if r.Status != http.StatusOK {
			t.Fatalf("integrations: %d %s", r.Status, r.Body)
		}
		rows := map[string]map[string]any{}
		for _, row := range r.JSON(t)["integrations"].([]any) {
			row := row.(map[string]any)
			rows[row["key"].(string)] = row
		}
		return rows
	}
	rows := page()
	if rows["withdrawals"]["state"] != "never" || rows["kyc_vendor"]["state"] != "off" || rows["helpdesk"]["state"] != "off" {
		t.Fatalf("before anything arrived: %v / %v / %v", rows["withdrawals"], rows["kyc_vendor"], rows["helpdesk"])
	}
	if admin := rows["operator_admin"]; admin["connection"] != "admin-simulator" || admin["simulated"] != true || admin["state"] != "ok" {
		t.Fatalf("admin %v", admin)
	}

	env.Withdraw(env.CleanCustomer("c1"), 5000)
	snapshot := map[string]any{"full_name": "Grace Hopper", "kyc_status": "verified", "account_status": "active",
		"balance_cents": 0, "created_at": testkit.Now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)}
	if r := env.Call(testkit.Platform, http.MethodPut, "/ingest/customers/c2", snapshot); r.Status != http.StatusOK {
		t.Fatalf("ingest: %d %s", r.Status, r.Body)
	}
	rows = page()
	if w := rows["withdrawals"]; w["state"] != "ok" || w["last_24h"] != float64(1) || w["last_at"] == nil {
		t.Fatalf("after a withdrawal: %v", w)
	}
	if s := rows["customer_data"]; s["last_at"] == nil || s["last_24h"].(float64) < 1 {
		t.Fatalf("snapshots %v", s)
	}
	env.Clock.Advance(3 * time.Hour)
	if w := page()["withdrawals"]; w["state"] != "quiet" {
		t.Fatalf("three hours later: %v", w)
	}
	// Reviewers don't see operations pages.
	if r := env.Call(testkit.Reviewer, http.MethodGet, "/ops/integrations", nil); r.Status != http.StatusForbidden {
		t.Fatalf("reviewer: %d", r.Status)
	}
}
