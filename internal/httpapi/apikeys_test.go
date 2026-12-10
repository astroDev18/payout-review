package httpapi_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/testkit"
)

// The operator's systems call us with a key an ops admin issued: shown once, stored as a hash,
// usable only with the platform role's permissions, and refused the moment it's revoked.
func TestOperatorSystemsUseRevocableAPIKeys(t *testing.T) {
	env := testkit.New(t)
	issue := func(userID string) testkit.Response {
		return env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/api-keys", map[string]any{"user_id": userID, "label": "Production wallet"})
	}
	r := issue("wallet-prod")
	if r.Status != http.StatusCreated || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("issue: %d %s", r.Status, r.Body)
	}
	issued := r.JSON(t)
	key, id := issued["key"].(string), issued["id"].(string)
	if !strings.HasPrefix(key, "prk_") {
		t.Fatalf("key %q", key)
	}
	snapshot := map[string]any{"full_name": "Grace Hopper", "kyc_status": "verified", "account_status": "active",
		"balance_cents": 0, "created_at": testkit.Now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)}
	ingest := func(key string) int {
		return env.Call("", http.MethodPut, "/ingest/customers/c9", snapshot, "Authorization", "Bearer "+key).Status
	}
	if status := ingest(key); status != http.StatusOK {
		t.Fatalf("ingest with the key: %d", status)
	}
	// What the key sends is attributed to the system it was issued for.
	if who := env.Scalar(`SELECT actor_id FROM ingest_events WHERE customer_id = 'c9'`); who != "wallet-prod" {
		t.Fatalf("attributed to %v", who)
	}
	// Only the hash is stored; the list never shows a secret.
	if n := env.Scalar(`SELECT count(*) FROM api_keys WHERE position(secret_hash IN convert_to($1, 'UTF8')) > 0`, key); n != int64(0) {
		t.Fatal("the key is stored as sent")
	}
	list := env.Call(testkit.OpsAdmin, http.MethodGet, "/admin/api-keys", nil)
	if strings.Contains(string(list.Body), strings.SplitN(key, "_", 3)[2]) || !strings.Contains(string(list.Body), "wallet-prod") {
		t.Fatalf("list: %s", list.Body)
	}

	// A key carries the platform role only: it can't do a person's work.
	if r := env.Call("", http.MethodGet, "/reviewer/queue", nil, "Authorization", "Bearer "+key); r.Status != http.StatusForbidden {
		t.Fatalf("platform key on the reviewer queue: %d", r.Status)
	}
	// A forged secret for a real key ID, or a made-up key, is refused.
	for _, bad := range []string{key[:len(key)-2] + "xx", "prk_nothing_here", "prk_"} {
		if status := ingest(bad); status != http.StatusUnauthorized {
			t.Errorf("%q: %d", bad, status)
		}
	}
	// Keys are only for systems, never for a person's account.
	if r := issue(testkit.Reviewer); r.Status != http.StatusConflict || !slices.Contains(r.ErrorCodes(t), "not_a_system") {
		t.Fatalf("key for a reviewer: %d %s", r.Status, r.Body)
	}
	// Only an admin issues keys.
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/admin/api-keys", map[string]any{"user_id": "x-sys", "label": "x"}); r.Status != http.StatusForbidden {
		t.Fatalf("reviewer issued a key: %d", r.Status)
	}

	// Rotation: a second key works alongside the first, then the first is revoked.
	second := issue("wallet-prod").JSON(t)["key"].(string)
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/api-keys/"+id+"/revoke", nil); r.Status != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", r.Status, r.Body)
	}
	if status := ingest(key); status != http.StatusUnauthorized {
		t.Fatalf("revoked key: %d", status)
	}
	if status := ingest(second); status != http.StatusOK {
		t.Fatalf("the new key after rotation: %d", status)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/api-keys/"+id+"/revoke", nil); r.Status != http.StatusConflict {
		t.Fatalf("revoked twice: %d", r.Status)
	}
	// Revoked stays revoked, even for the database's owner, and keys are never deleted.
	if err := env.TryExec(`UPDATE api_keys SET revoked_at = NULL, revoked_by = NULL WHERE id = $1`, id); err == nil {
		t.Fatal("a revoked key was revived")
	}
	if err := env.TryExec(`DELETE FROM api_keys WHERE id = $1`, id); err == nil {
		t.Fatal("a key was deleted")
	}
	events := env.Scalar(`SELECT string_agg(event, ',' ORDER BY id) FROM account_events WHERE user_id = 'wallet-prod'`)
	if events != "created,key_issued,key_issued,key_revoked" {
		t.Fatalf("account events %v", events)
	}
}
