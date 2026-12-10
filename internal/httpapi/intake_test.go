package httpapi_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/testkit"
)

func withdrawalBody(c testkit.Customer, reference string, cents int64) map[string]any {
	return map[string]any{
		"external_reference": reference, "customer_id": c.ID, "payout_method_id": c.CardID,
		"amount_cents": cents, "currency": "USD",
	}
}

func TestACleanWithdrawalIsQueuedWithAnApproveRecommendationAndNeverPaid(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]

	outcome, reasons := env.Recommendation(id)
	if outcome != "approve" || len(reasons) != 0 {
		t.Fatalf("got %s %v, want approve with no reasons", outcome, reasons)
	}
	// Every payout needs a human: even a perfect one waits in the queue.
	if status := env.Status(id); status != "queued" {
		t.Fatalf("status = %s, want queued", status)
	}
}

func TestAHeldWithdrawalSaysExactlyWhy(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Exec(`UPDATE deposits SET status = 'pending' WHERE id = 'c1-deposit-3'`)
	id := env.Withdraw(c, 20000)["id"]

	investigation := env.Investigation(id)
	recommendation := investigation["recommendation"].(map[string]any)
	if recommendation["outcome"] != "hold" {
		t.Fatalf("outcome = %v", recommendation["outcome"])
	}
	for _, check := range recommendation["checks"].([]any) {
		check := check.(map[string]any)
		if check["check"] != "source_of_funds" {
			continue
		}
		reason := check["reasons"].([]any)[0].(map[string]any)
		if reason["code"] != "deposit_pending" ||
			reason["message"] != "Deposit c1-deposit-3 of $500.00 on 2026-10-26 has not settled." {
			t.Fatalf("reason = %v", reason)
		}
		return
	}
	t.Fatal("no source_of_funds check in the recommendation")
}

func TestARetryWithTheSameKeyNeverCreatesASecondWithdrawal(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	body, key := withdrawalBody(c, "wd-retry", 20000), uuid.NewString()

	first := env.Submit(body, key)
	second := env.Submit(body, key)
	if first.Status != http.StatusCreated || second.Status != http.StatusOK {
		t.Fatalf("statuses %d then %d, want 201 then 200", first.Status, second.Status)
	}
	if first.JSON(t)["id"] != second.JSON(t)["id"] {
		t.Fatal("the retry returned a different withdrawal")
	}
	if count := env.Scalar(`SELECT count(*) FROM withdrawals`); count != int64(1) {
		t.Fatalf("%v withdrawals, want 1", count)
	}

	changed := withdrawalBody(c, "wd-retry", 30000)
	if response := env.Submit(changed, key); response.Status != http.StatusConflict ||
		!slices.Contains(response.ErrorCodes(t), "idempotency_key_reused") {
		t.Fatalf("reused key with a new body: %d %s", response.Status, response.Body)
	}
}

func TestConcurrentRetriesCreateOneWithdrawal(t *testing.T) {
	env := testkit.New(t)
	body, key := withdrawalBody(env.CleanCustomer("c1"), "wd-race", 20000), uuid.NewString()
	var wg sync.WaitGroup
	statuses := make([]int, 8)
	for i := range statuses {
		wg.Go(func() { statuses[i] = env.Submit(body, key).Status })
	}
	wg.Wait()
	if count := env.Scalar(`SELECT count(*) FROM withdrawals`); count != int64(1) {
		t.Fatalf("%v withdrawals from one key, want 1 (statuses %v)", count, statuses)
	}
}

func TestAnExternalReferenceIsUsedOnce(t *testing.T) {
	env := testkit.New(t)
	body := withdrawalBody(env.CleanCustomer("c1"), "wd-once", 20000)
	env.Submit(body, uuid.NewString())
	response := env.Submit(body, uuid.NewString())
	if response.Status != http.StatusConflict ||
		!slices.Contains(response.ErrorCodes(t), "duplicate_external_reference") {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
}

func TestEveryInputProblemIsReportedAtOnce(t *testing.T) {
	env := testkit.New(t)
	response := env.Submit(map[string]any{
		"external_reference": "", "customer_id": "c1", "payout_method_id": "x", "amount_cents": 0, "currency": "EUR",
	}, uuid.NewString())
	want := []string{"invalid_identifier", "invalid_amount", "unsupported_currency"}
	if response.Status != http.StatusUnprocessableEntity || !slices.Equal(response.ErrorCodes(t), want) {
		t.Fatalf("%d %v, want 422 %v", response.Status, response.ErrorCodes(t), want)
	}

	unknown := env.Submit(map[string]any{
		"external_reference": "wd-1", "customer_id": "nobody", "payout_method_id": "nothing", "amount_cents": 100, "currency": "USD",
	}, uuid.NewString())
	if !slices.Equal(unknown.ErrorCodes(t), []string{"unknown_customer", "unknown_payout_method"}) {
		t.Fatalf("%v", unknown.ErrorCodes(t))
	}

	typo := env.Submit(map[string]any{
		"external_reference": "wd-1", "customer_id": "c1", "payout_method": "x", "amount_cents": 100, "currency": "USD",
	}, uuid.NewString())
	if typo.Status != http.StatusUnprocessableEntity ||
		!slices.Equal(typo.ErrorCodes(t), []string{"invalid_json"}) {
		t.Fatalf("an unknown field must be an error, got %d %s", typo.Status, typo.Body)
	}

	noKey := env.Call(
		testkit.Platform,
		http.MethodPost,
		"/withdrawals",
		withdrawalBody(testkit.Customer{ID: "c1", CardID: "x"}, "wd-2", 100),
	)
	if !slices.Equal(noKey.ErrorCodes(t), []string{"invalid_idempotency_key"}) {
		t.Fatalf("%v", noKey.ErrorCodes(t))
	}
}

func TestTheIntakeIsAuditedAsWhoDidWhat(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	trail := env.Call(testkit.Compliance, http.MethodGet, "/compliance/withdrawals/"+id.(string)+"/audit", nil).
		JSON(t)
	var got [][2]string
	for _, event := range trail["events"].([]any) {
		event := event.(map[string]any)
		got = append(got, [2]string{event["action"].(string), event["actor_id"].(string)})
	}
	want := [][2]string{{"received", testkit.Platform}, {"investigated", "automated-reviewer"}}
	if !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

func TestTheCustomersWaitRunsFromWhenTheyAsked(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Ledger(c.ID, "withdrawal_reserve", -20000, testkit.Now, "withdrawal_reference", "wd-asked")
	env.Exec(`UPDATE customers SET balance_cents = balance_cents - 20000 WHERE id = 'c1'`)
	asked := testkit.Now.Add(-5 * time.Hour)
	body := withdrawalBody(c, "wd-asked", 20000)
	body["customer_requested_at"] = asked.Format(time.RFC3339)
	id := env.Submit(body, uuid.NewString()).JSON(t)["id"]

	if got := env.Investigation(id)["customer_requested_at"]; got != asked.Format(time.RFC3339) {
		t.Fatalf("customer_requested_at = %v, want %v", got, asked)
	}
	workload := env.Call(testkit.OpsAdmin, http.MethodGet, "/ops/workload", nil).JSON(t)
	if workload["overdue_unclaimed"] != float64(1) {
		t.Fatalf("a customer waiting 5h is past the 2h target: %v", workload)
	}

	for _, at := range []time.Time{testkit.Now.Add(time.Hour), testkit.Now.Add(-31 * 24 * time.Hour)} {
		body := withdrawalBody(c, "wd-bad-"+at.Format("150405"), 100)
		body["customer_requested_at"] = at.Format(time.RFC3339)
		response := env.Submit(body, uuid.NewString())
		if !slices.Contains(response.ErrorCodes(t), "invalid_customer_requested_at") {
			t.Fatalf("customer_requested_at %v: %d %s", at, response.Status, response.Body)
		}
	}
}

func TestAReviewerCanOpenALinkedCustomer(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	profile := env.Call(testkit.Reviewer, http.MethodGet, "/customers/c1", nil)
	if profile.Status != http.StatusOK || profile.JSON(t)["context"].(map[string]any)["full_name"] != "Ada Lovelace" {
		t.Fatalf("%d %s", profile.Status, profile.Body)
	}
	if missing := env.Call(testkit.Reviewer, http.MethodGet, "/customers/nobody", nil); missing.Status != http.StatusNotFound {
		t.Fatalf("unknown customer: %d", missing.Status)
	}
}
