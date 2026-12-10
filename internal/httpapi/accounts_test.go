package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"payoutreview/internal/accounts"
	"payoutreview/internal/testkit"
)

const tempPassword = "correct horse battery staple"

// withToken calls the API with a raw bearer token (or none), as a browser after sign-in does.
func withToken(t *testing.T, env *testkit.Env, token, method, path string, body any) testkit.Response {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	request, err := http.NewRequest(method, env.Server.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var out bytes.Buffer
	_, _ = out.ReadFrom(response.Body)
	return testkit.Response{Status: response.StatusCode, Body: out.Bytes(), Header: response.Header}
}

func signIn(t *testing.T, env *testkit.Env, user, password, code string) testkit.Response {
	t.Helper()
	return withToken(t, env, "", http.MethodPost, "/auth/sign-in", map[string]any{"user_id": user, "password": password, "code": code})
}

// enrol signs a new account in for the first time, enrols its authenticator, and returns the
// secret and the first session's token.
func enrol(t *testing.T, env *testkit.Env, user string) (string, string) {
	t.Helper()
	first := signIn(t, env, user, tempPassword, "")
	if first.Status != http.StatusOK {
		t.Fatalf("first sign-in: %d %s", first.Status, first.Body)
	}
	secret := first.JSON(t)["enroll"].(map[string]any)["secret"].(string)
	code, _ := accounts.CodeAt(secret, env.Clock.Now())
	second := signIn(t, env, user, tempPassword, code)
	if second.Status != http.StatusOK {
		t.Fatalf("enrolment sign-in: %d %s", second.Status, second.Body)
	}
	return secret, second.JSON(t)["session"].(map[string]any)["token"].(string)
}

// A pilot's sign-in: the operator's admin adds an account; the person signs in with the password,
// enrols an authenticator, and gets a session that expires, and that signing out, a role change
// or disabling ends at once. A wrong part is never named, and 5 failures lock the account.
func TestSignInWithMFAAndAdminManagedAccounts(t *testing.T) {
	env := testkit.New(t)
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts", map[string]any{"user_id": "jane.doe", "role": "reviewer", "password": tempPassword}); r.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/admin/accounts", map[string]any{"user_id": "x", "role": "ops_admin", "password": tempPassword}); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer added an account: %d", r.Status)
	}
	for _, bad := range []map[string]any{
		{"user_id": "agent.smith", "role": "agent", "password": tempPassword},
		{"user_id": "short.pw", "role": "reviewer", "password": "short"},
	} {
		if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts", bad); r.Status != http.StatusBadRequest && r.Status != http.StatusUnprocessableEntity {
			t.Fatalf("created %v: %d", bad, r.Status)
		}
	}

	// The same answer for a wrong password and an unknown user.
	wrong, unknown := signIn(t, env, "jane.doe", "not the password!!", ""), signIn(t, env, "nobody", tempPassword, "")
	if wrong.Status != http.StatusUnauthorized || unknown.Status != http.StatusUnauthorized || !bytes.Equal(problemMessage(t, wrong), problemMessage(t, unknown)) {
		t.Fatalf("wrong %d %s / unknown %d %s", wrong.Status, wrong.Body, unknown.Status, unknown.Body)
	}

	secret, token := enrol(t, env, "jane.doe")
	if me := withToken(t, env, token, http.MethodGet, "/auth/me", nil).JSON(t); me["user_id"] != "jane.doe" || me["role"] != "reviewer" {
		t.Fatalf("me %v", me)
	}
	if r := withToken(t, env, token, http.MethodGet, "/cases?view=open", nil); r.Status != http.StatusOK {
		t.Fatalf("cases with a session: %d", r.Status)
	}
	// Enrolled: the password alone no longer signs in.
	if r := signIn(t, env, "jane.doe", tempPassword, ""); r.Status != http.StatusUnauthorized {
		t.Fatalf("password without a code: %d %s", r.Status, r.Body)
	}

	// A role change ends the session: its token carries the old role.
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts/jane.doe/role", map[string]any{"role": "support", "note": "Moved to support"}); r.Status != http.StatusNoContent {
		t.Fatalf("role: %d %s", r.Status, r.Body)
	}
	if r := withToken(t, env, token, http.MethodGet, "/auth/me", nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("old-role token still works: %d", r.Status)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts/ops-admin/role", map[string]any{"role": "reviewer", "note": "x"}); r.Status != http.StatusForbidden {
		t.Fatalf("an admin changed their own role: %d", r.Status)
	}

	// Sign-out revokes the session.
	env.Clock.Advance(time.Minute)
	code, _ := accounts.CodeAt(secret, env.Clock.Now())
	token = signIn(t, env, "jane.doe", tempPassword, code).JSON(t)["session"].(map[string]any)["token"].(string)
	if r := withToken(t, env, token, http.MethodPost, "/auth/sign-out", nil); r.Status != http.StatusNoContent {
		t.Fatalf("sign out: %d", r.Status)
	}
	if r := withToken(t, env, token, http.MethodGet, "/auth/me", nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("signed-out token still works: %d", r.Status)
	}

	// A session expires after a working day.
	env.Clock.Advance(time.Minute)
	code, _ = accounts.CodeAt(secret, env.Clock.Now())
	token = signIn(t, env, "jane.doe", tempPassword, code).JSON(t)["session"].(map[string]any)["token"].(string)
	env.Clock.Advance(accounts.SessionLifetime + time.Minute)
	if r := withToken(t, env, token, http.MethodGet, "/auth/me", nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("expired session still works: %d", r.Status)
	}

	// Disabling ends sessions and stops sign-in.
	code, _ = accounts.CodeAt(secret, env.Clock.Now())
	token = signIn(t, env, "jane.doe", tempPassword, code).JSON(t)["session"].(map[string]any)["token"].(string)
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts/jane.doe/disable", map[string]any{"note": "Left the team"}); r.Status != http.StatusNoContent {
		t.Fatalf("disable: %d %s", r.Status, r.Body)
	}
	if r := withToken(t, env, token, http.MethodGet, "/auth/me", nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("disabled account's token still works: %d", r.Status)
	}
	env.Clock.Advance(time.Minute)
	code, _ = accounts.CodeAt(secret, env.Clock.Now())
	if r := signIn(t, env, "jane.doe", tempPassword, code); r.Status != http.StatusUnauthorized {
		t.Fatalf("disabled account signed in: %d", r.Status)
	}

	// Five failures lock the account, even against the right password and code.
	env.Call(testkit.OpsAdmin, http.MethodPost, "/admin/accounts", map[string]any{"user_id": "sam.lee", "role": "reviewer", "password": tempPassword})
	secret, _ = enrol(t, env, "sam.lee")
	for range accounts.MaxFailures {
		signIn(t, env, "sam.lee", "wrong password here", "000000")
	}
	env.Clock.Advance(time.Minute)
	code, _ = accounts.CodeAt(secret, env.Clock.Now())
	if r := signIn(t, env, "sam.lee", tempPassword, code); r.Status != http.StatusUnauthorized {
		t.Fatalf("locked account signed in: %d", r.Status)
	}
	env.Clock.Advance(accounts.LockFor)
	code, _ = accounts.CodeAt(secret, env.Clock.Now())
	if r := signIn(t, env, "sam.lee", tempPassword, code); r.Status != http.StatusOK {
		t.Fatalf("lock didn't lift: %d %s", r.Status, r.Body)
	}

	// Every change and outcome is on record, and the app role can't rewrite a role to a non-staff one.
	events := env.Scalar(`SELECT string_agg(event, ',' ORDER BY id) FROM account_events WHERE user_id = 'jane.doe'`).(string)
	for _, want := range []string{"created", "sign_in_failed", "mfa_enrolled", "signed_in", "role_changed", "signed_out", "disabled"} {
		if !bytes.Contains([]byte(events), []byte(want)) {
			t.Errorf("no %s event in %s", want, events)
		}
	}
	if err := env.TryExecAsApp(`UPDATE users SET role = 'agent' WHERE id = 'reviewer-1'`); err == nil {
		t.Fatal("the app role made a reviewer an agent")
	}
}

func problemMessage(t *testing.T, r testkit.Response) []byte {
	t.Helper()
	var body struct {
		Errors []struct{ Message string } `json:"errors"`
	}
	_ = json.Unmarshal(r.Body, &body)
	if len(body.Errors) == 0 {
		return nil
	}
	return []byte(body.Errors[0].Message)
}

// The RFC 6238 test vector (SHA-1, T = 59s): the code an authenticator app shows.
func TestTOTPMatchesTheRFC(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // base32 of "12345678901234567890"
	code, err := accounts.CodeAt(secret, time.Unix(59, 0))
	if err != nil || code != "287082" {
		t.Fatalf("code %s, %v; RFC 6238 says 287082", code, err)
	}
	if !accounts.ValidCode(secret, "287082", time.Unix(59+30, 0)) || accounts.ValidCode(secret, "287082", time.Unix(59+90, 0)) {
		t.Fatal("drift window wrong: one step either way")
	}
}
