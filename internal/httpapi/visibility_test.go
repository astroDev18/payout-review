package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/auth"
	"payoutreview/internal/domain"
	"payoutreview/internal/testkit"
)

// Words that only appear in internal reasoning. None may reach support, the platform or a customer.
var internalMarkers = []string{
	"recommendation",
	"reasons",
	"evidence",
	"narrative",
	"note",
	"Waiting for KYC",
	"kyc",
}

func assertNoInternals(t *testing.T, who string, body []byte) {
	t.Helper()
	for _, marker := range internalMarkers {
		if strings.Contains(strings.ToLower(string(body)), strings.ToLower(marker)) {
			t.Errorf("%s sees %q in %s", who, marker, body)
		}
	}
}

func heldWithdrawal(t *testing.T, env *testkit.Env) string {
	t.Helper()
	c := env.CleanCustomer("c1")
	env.Exec(`INSERT INTO users (id, role, customer_id) VALUES ('customer-c1', 'customer', 'c1')`)
	env.Exec(`UPDATE customers SET kyc_status = 'pending' WHERE id = 'c1'`)
	id := env.Withdraw(c, 20000)["id"].(string)
	env.Claim(testkit.Reviewer, id)
	env.Call(
		testkit.Reviewer,
		http.MethodPost,
		path(id, "hold"),
		map[string]any{"note": "Waiting for KYC documents"},
	)
	return id
}

func TestSupportPlatformAndCustomerSeeStatusButNeverReasons(t *testing.T) {
	env := testkit.New(t)
	id := heldWithdrawal(t, env)

	support := env.Call(testkit.Support, http.MethodGet, "/support/withdrawals/"+id, nil)
	platform := env.Call(testkit.Platform, http.MethodGet, "/withdrawals/"+id, nil)
	customer := env.Call("customer-c1", http.MethodGet, "/customer/withdrawals/"+id, nil)
	for who, response := range map[string]testkit.Response{"support": support, "platform": platform, "customer": customer} {
		if response.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", who, response.Status, response.Body)
		}
		assertNoInternals(t, who, response.Body)
	}
	// Support sees each step; the customer sees only a coarse status.
	if steps := support.JSON(t)["steps"].([]any); len(steps) != 4 {
		t.Errorf("support steps = %v, want received, investigated, claimed, held", steps)
	}
	if status := customer.JSON(t)["status"]; status != "in_review" {
		t.Errorf("customer status = %v, want in_review: a hold must not show", status)
	}
}

func TestACustomerSeesOnlyTheirOwnWithdrawals(t *testing.T) {
	env := testkit.New(t)
	id := heldWithdrawal(t, env)
	env.CleanCustomer("c2")
	env.Exec(`INSERT INTO users (id, role, customer_id) VALUES ('customer-c2', 'customer', 'c2')`)
	if response := env.Call("customer-c2", http.MethodGet, "/customer/withdrawals/"+id, nil); response.Status != http.StatusNotFound {
		t.Fatalf("another customer's withdrawal: %d", response.Status)
	}
	if list := env.Call("customer-c2", http.MethodGet, "/customer/withdrawals", nil).List(t); len(list) != 0 {
		t.Fatalf("customer c2 listed %v", list)
	}
}

func TestReviewersSeeOnlyTheirOwnInvestigationsIncludingAfterDeciding(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	if response := env.Call(testkit.Reviewer, http.MethodGet, "/reviewer/withdrawals/"+id, nil); response.Status != http.StatusOK {
		t.Fatalf("the deciding reviewer after deciding: %d", response.Status)
	}
	if response := env.Call(testkit.Reviewer2, http.MethodGet, "/reviewer/withdrawals/"+id, nil); response.Status != http.StatusNotFound {
		t.Fatalf("another reviewer: %d", response.Status)
	}
}

func TestEachRoleReachesOnlyItsOwnEndpoints(t *testing.T) {
	env := testkit.New(t)
	id := heldWithdrawal(t, env)
	routes := []struct {
		method, path string
		allowed      []string
	}{
		{http.MethodGet, "/reviewer/queue", []string{testkit.Reviewer}},
		{http.MethodGet, "/ops/withdrawals/" + id, []string{testkit.OpsAdmin}},
		{http.MethodGet, "/ops/workload", []string{testkit.OpsAdmin}},
		{http.MethodGet, "/compliance/decisions", []string{testkit.OpsAdmin, testkit.Compliance}},
		{
			http.MethodGet,
			"/compliance/withdrawals/" + id + "/audit",
			[]string{testkit.OpsAdmin, testkit.Compliance},
		},
		{http.MethodGet, "/compliance/sar-candidates", []string{testkit.OpsAdmin, testkit.Compliance}},
		{
			http.MethodGet,
			"/support/withdrawals/" + id,
			[]string{testkit.OpsAdmin, testkit.Support, testkit.Platform},
		},
		{http.MethodGet, "/customer/withdrawals", []string{"customer-c1"}},
		{http.MethodGet, "/customers/c1", []string{testkit.Reviewer, testkit.OpsAdmin}},
	}
	everyone := []string{
		testkit.Platform,
		testkit.Reviewer,
		testkit.OpsAdmin,
		testkit.Compliance,
		testkit.Support,
		"customer-c1",
		"automated-reviewer",
		"payment-provider",
	}
	for _, route := range routes {
		for _, user := range everyone {
			response := env.Call(user, route.method, route.path, nil)
			allowed := false
			for _, a := range route.allowed {
				allowed = allowed || a == user
			}
			if allowed != (response.Status == http.StatusOK) {
				t.Errorf("%s %s as %s: %d", route.method, route.path, user, response.Status)
			}
		}
	}
	if response := env.Call("", http.MethodGet, "/reviewer/queue", nil); response.Status != http.StatusUnauthorized {
		t.Errorf("no token: %d", response.Status)
	}
}

func TestComplianceIsReadOnly(t *testing.T) {
	env := testkit.New(t)
	id := heldWithdrawal(t, env)
	for _, write := range [][2]string{
		{http.MethodPost, "/ops/withdrawals/" + id + "/assign"},
		{http.MethodPost, path(id, "decision")},
		{http.MethodPost, "/withdrawals"},
	} {
		if response := env.Call(testkit.Compliance, write[0], write[1], map[string]any{}); response.Status != http.StatusForbidden {
			t.Errorf("compliance %s %s: %d", write[0], write[1], response.Status)
		}
	}
}

func TestATokenWhoseRoleDisagreesWithTheDirectoryIsRefused(t *testing.T) {
	env := testkit.New(t)
	// A token minted as a reviewer for someone our directory lists as support.
	token, err := auth.IssueToken(
		testkit.TokenSecret,
		testkit.Support,
		domain.RoleReviewer,
		time.Hour,
		time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, env.Server.URL+"/reviewer/queue", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", response.StatusCode)
	}
}
