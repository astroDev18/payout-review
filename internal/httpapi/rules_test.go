package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"payoutreview/internal/investigation"
	"payoutreview/internal/rules"
	"payoutreview/internal/testkit"
)

// thresholds is the built-in set with some fields changed, as a publish body sends it.
func thresholds(changes map[string]int64) map[string]any {
	out := map[string]any{}
	for name, value := range rules.ThresholdsOf(investigation.BuiltInPolicy()) {
		out[name] = value
	}
	for name, value := range changes {
		out[name] = value
	}
	return out
}

func publishPolicy(env *testkit.Env, user string, basedOn int, changes map[string]int64, note string) testkit.Response {
	return env.Call(user, http.MethodPost, "/policies", map[string]any{
		"case_type": "withdrawal", "based_on_version": basedOn, "note": note, "thresholds": thresholds(changes),
	})
}

func publishProcedure(env *testkit.Env, user, reasonCode string, basedOn int) testkit.Response {
	return env.Call(user, http.MethodPost, "/procedures", map[string]any{
		"case_type": "withdrawal", "reason_code": reasonCode, "based_on_version": basedOn,
		"verify":        "The amount and the customer's recent payout history.",
		"where_to_look": "Admin > Customer > Payouts.",
		"what_to_do":    "Approve if the history supports it; otherwise hold and ask the customer.",
		"escalate_when": "Above $25,000, to the risk lead.",
		"note":          "First version.",
	})
}

func lowerLimit(env *testkit.Env, basedOn int, cents int64) {
	env.T.Helper()
	response := publishPolicy(env, testkit.OpsAdmin, basedOn,
		map[string]int64{"large_withdrawal_cents": cents}, "Lower the review limit")
	if response.Status != http.StatusCreated {
		env.T.Fatalf("publish: %d %s", response.Status, response.Body)
	}
}

func policyVersion(env *testkit.Env, id any) string {
	env.T.Helper()
	return env.Investigation(id)["recommendation"].(map[string]any)["policy_version"].(string)
}

// The demo flow: lower a limit, re-run a case, and watch the recommendation change; the policy
// history and the case's audit trail show the change and who made it.
func TestLoweringALimitChangesTheRecommendationOnReRun(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	if outcome, _ := env.Recommendation(id); outcome != "approve" {
		t.Fatalf("before = %s", outcome)
	}
	if version := policyVersion(env, id); version != investigation.BuiltInPolicy().Version {
		t.Fatalf("before ran under %s", version)
	}
	env.Claim(testkit.Reviewer, id)
	lowerLimit(env, 0, 15000)

	rerun := env.Call(testkit.Reviewer, http.MethodPost, path(id, "reinvestigate"), nil)
	if rerun.Status != http.StatusOK {
		t.Fatalf("reinvestigate: %d %s", rerun.Status, rerun.Body)
	}
	outcome, codes := env.Recommendation(id)
	if outcome != "hold" || !slices.Contains(codes, "withdrawal_above_limit") {
		t.Fatalf("after = %s %v", outcome, codes)
	}
	if version := policyVersion(env, id); version != "withdrawal.v1" {
		t.Fatalf("after ran under %s", version)
	}

	history := env.Call(testkit.Compliance, http.MethodGet, "/policies", nil).JSON(t)
	active := history["active"].(map[string]any)
	changes := active["changes"].([]any)
	if active["label"] != "withdrawal.v1" || active["published_by"] != testkit.OpsAdmin ||
		active["note"] != "Lower the review limit" || len(changes) != 1 ||
		changes[0].(map[string]any)["field"] != "large_withdrawal_cents" ||
		changes[0].(map[string]any)["to"] != float64(15000) {
		t.Fatalf("history = %v", active)
	}

	trail := env.Call(testkit.Compliance, http.MethodGet, fmt.Sprintf("/compliance/withdrawals/%v/audit", id), nil).JSON(t)
	found := false
	for _, event := range trail["events"].([]any) {
		e := event.(map[string]any)
		if e["action"] == "reinvestigated" && strings.Contains(fmt.Sprint(e["details"]), "withdrawal.v1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the audit trail doesn't show the re-run under withdrawal.v1: %v", trail["events"])
	}
}

// Each recommendation names the version whose numbers it used, not merely the current one.
func TestEachRecommendationNamesTheVersionWhoseNumbersItUsed(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	before := env.Withdraw(c, 20000)["id"]
	lowerLimit(env, 0, 15000)
	after := env.Withdraw(c, 20000)["id"]

	if version := policyVersion(env, before); version != investigation.BuiltInPolicy().Version {
		t.Fatalf("first recommendation names %s", version)
	}
	if version := policyVersion(env, after); version != "withdrawal.v1" {
		t.Fatalf("second recommendation names %s", version)
	}
	messages := fmt.Sprint(env.Investigation(after)["recommendation"])
	if !strings.Contains(messages, "$150.00 review limit") {
		t.Fatalf("the reason doesn't quote v1's limit: %s", messages)
	}
	if outcome, _ := env.Recommendation(before); outcome != "approve" {
		t.Fatalf("the earlier recommendation changed: %s", outcome)
	}
}

func TestOnlyOpsCanPublishAndOnlyWithANote(t *testing.T) {
	env := testkit.New(t)
	for _, user := range []string{testkit.Reviewer, testkit.Compliance, testkit.Support, testkit.Platform} {
		if response := publishPolicy(env, user, 0, map[string]int64{"structuring_count": 4}, "x"); response.Status != http.StatusForbidden {
			t.Errorf("%s publishing a policy: %d", user, response.Status)
		}
		if response := publishProcedure(env, user, "kyc_not_verified", 0); response.Status != http.StatusForbidden {
			t.Errorf("%s publishing a procedure: %d", user, response.Status)
		}
	}
	response := publishPolicy(env, testkit.OpsAdmin, 0, map[string]int64{"structuring_count": 4}, "  ")
	if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "note_required") {
		t.Fatalf("publish without a note: %d %s", response.Status, response.Body)
	}
	// The database refuses a version from anyone but ops, and one without a note.
	insert := `INSERT INTO policy_versions (case_type, version, label, thresholds, auto_hold_enabled,
		auto_clear_enabled, auto_clear_max_cents, auto_clear_daily_cents, automation_paused, note,
		published_by, published_at) VALUES ('withdrawal', 1, 'withdrawal.v1', '{}', false, false, 0, 0,
		false, $1, $2, now())`
	if err := env.TryExec(insert, "a note", testkit.Reviewer); err == nil {
		t.Error("the database accepted a reviewer's policy version")
	}
	if err := env.TryExec(insert, " ", testkit.OpsAdmin); err == nil {
		t.Error("the database accepted a policy version without a note")
	}
}

func TestHardStopsCannotBeConfiguredAway(t *testing.T) {
	env := testkit.New(t)
	for _, field := range []string{"kyc_required", "account_standing_check", "block_unknown_states", "chargeback_is_hard_stop"} {
		body := map[string]any{"case_type": "withdrawal", "based_on_version": 0, "note": "try", "thresholds": thresholds(nil)}
		body["thresholds"].(map[string]any)[field] = 0
		response := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", body)
		if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "hard_stop_not_configurable") ||
			!strings.Contains(string(response.Body), "thresholds."+field) {
			t.Errorf("%s: %d %s", field, response.Status, response.Body)
		}
	}
	if count := env.Scalar(`SELECT count(*) FROM policy_versions`); count != int64(0) {
		t.Fatalf("%v versions published", count)
	}
}

func TestAThresholdOutOfRangeIsRefusedWithTheFieldNamed(t *testing.T) {
	env := testkit.New(t)
	cases := map[string]int64{"large_withdrawal_cents": -1, "rapid_window_hours": 0, "min_turnover_percent": 101}
	for field, value := range cases {
		response := publishPolicy(env, testkit.OpsAdmin, 0, map[string]int64{field: value}, "bad")
		if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "out_of_range") ||
			!strings.Contains(string(response.Body), `"thresholds.`+field+`"`) {
			t.Errorf("%s = %d: %d %s", field, value, response.Status, response.Body)
		}
	}
	missing := thresholds(nil)
	delete(missing, "structuring_count")
	response := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies",
		map[string]any{"case_type": "withdrawal", "based_on_version": 0, "note": "x", "thresholds": missing})
	if response.Status != http.StatusUnprocessableEntity || !slices.Contains(response.ErrorCodes(t), "threshold_required") {
		t.Fatalf("missing field: %d %s", response.Status, response.Body)
	}
	unchanged := publishPolicy(env, testkit.OpsAdmin, 0, nil, "no change")
	if !slices.Contains(unchanged.ErrorCodes(t), "no_change") {
		t.Fatalf("identical publish: %d %s", unchanged.Status, unchanged.Body)
	}
}

// Two ops users publish at the same moment: one becomes the next version, the other must re-read.
func TestConcurrentPublishesMakeOneVersionAndRefuseTheOther(t *testing.T) {
	env := testkit.New(t)
	env.Exec(`INSERT INTO users (id, role) VALUES ('ops-admin-2', 'ops_admin')`)
	var wait sync.WaitGroup
	statuses := make([]int, 2)
	for i, user := range []string{testkit.OpsAdmin, "ops-admin-2"} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			statuses[i] = publishPolicy(env, user, 0, map[string]int64{"structuring_count": int64(4 + i)}, "race").Status
		}()
	}
	wait.Wait()
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{http.StatusCreated, http.StatusConflict}) {
		t.Fatalf("statuses = %v", statuses)
	}
	if count := env.Scalar(`SELECT count(*) FROM policy_versions`); count != int64(1) {
		t.Fatalf("%v versions", count)
	}
	stale := publishPolicy(env, testkit.OpsAdmin, 0, map[string]int64{"structuring_count": 9}, "stale")
	if stale.Status != http.StatusConflict || !slices.Contains(stale.ErrorCodes(t), "stale_policy") {
		t.Fatalf("publish on an old version: %d %s", stale.Status, stale.Body)
	}
	if next := publishPolicy(env, testkit.OpsAdmin, 1, map[string]int64{"structuring_count": 9}, "re-read"); next.Status != http.StatusCreated {
		t.Fatalf("publish after re-reading: %d %s", next.Status, next.Body)
	}
	// The database refuses a skipped number too.
	err := env.TryExec(`INSERT INTO policy_versions (case_type, version, label, thresholds, auto_hold_enabled,
		auto_clear_enabled, auto_clear_max_cents, auto_clear_daily_cents, automation_paused, note,
		published_by, published_at) VALUES ('withdrawal', 5, 'withdrawal.v5', '{}', false, false, 0, 0,
		false, 'skip', 'ops-admin', now())`)
	if err == nil {
		t.Fatal("the database accepted version 5 after version 2")
	}
}

// A case reviewed under one version and approved after a newer one is published re-runs under
// the newer one, and is refused if the result changed.
func TestApprovalReRunsUnderTheVersionPublishedSinceReview(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	env.Claim(testkit.Reviewer, id)
	lowerLimit(env, 0, 15000)
	response := env.Decide(testkit.Reviewer, id, "approve", "")
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "evidence_changed") {
		t.Fatalf("approve after a stricter version: %d %s", response.Status, response.Body)
	}
	if status := env.Status(id); status != "claimed" {
		t.Fatalf("status = %s", status)
	}
}

func TestPolicyAndProcedureVersionsCannotBeRewritten(t *testing.T) {
	env := testkit.New(t)
	lowerLimit(env, 0, 15000)
	if response := publishProcedure(env, testkit.OpsAdmin, "withdrawal_above_limit", 0); response.Status != http.StatusCreated {
		t.Fatalf("publish procedure: %d %s", response.Status, response.Body)
	}
	for _, statement := range []string{
		`UPDATE policy_versions SET note = 'rewritten'`,
		`DELETE FROM policy_versions`,
		`TRUNCATE policy_versions CASCADE`,
		`UPDATE procedure_versions SET what_to_do = 'anything'`,
		`DELETE FROM procedure_versions`,
		`TRUNCATE procedure_versions CASCADE`,
		`DELETE FROM reason_codes`,
	} {
		if err := env.TryExec(statement); err == nil {
			t.Errorf("the owner could run %q", statement)
		}
		if err := env.TryExecAsApp(statement); err == nil {
			t.Errorf("the app login could run %q", statement)
		}
	}
}

func TestAProcedureMustNameARealReasonAndBuildOnTheLatestVersion(t *testing.T) {
	env := testkit.New(t)
	unknown := publishProcedure(env, testkit.OpsAdmin, "made_up_reason", 0)
	if unknown.Status != http.StatusUnprocessableEntity || !slices.Contains(unknown.ErrorCodes(t), "unknown_reason_code") {
		t.Fatalf("unknown reason: %d %s", unknown.Status, unknown.Body)
	}
	err := env.TryExec(`INSERT INTO procedure_versions (case_type, reason_code, version, verify,
		where_to_look, what_to_do, escalate_when, note, source, published_by, published_at)
		VALUES ('withdrawal', 'made_up_reason', 1, 'v', 'w', 'd', 'e', 'n', 'manual', 'ops-admin', now())`)
	if err == nil {
		t.Fatal("the database accepted a procedure for a reason no check gives")
	}
	if first := publishProcedure(env, testkit.OpsAdmin, "payout_method_new", 0); first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}
	stale := publishProcedure(env, testkit.OpsAdmin, "payout_method_new", 0)
	if stale.Status != http.StatusConflict || !slices.Contains(stale.ErrorCodes(t), "stale_procedure") {
		t.Fatalf("stale: %d %s", stale.Status, stale.Body)
	}
	long := map[string]any{
		"case_type": "withdrawal", "reason_code": "payout_method_new", "based_on_version": 1,
		"verify": strings.Repeat("x", rules.MaxProcedureField+1), "where_to_look": "w", "what_to_do": "d",
		"escalate_when": "e", "note": "n",
	}
	if response := env.Call(testkit.OpsAdmin, http.MethodPost, "/procedures", long); !slices.Contains(response.ErrorCodes(t), "too_long") {
		t.Fatalf("a long field: %d %s", response.Status, response.Body)
	}
	history := env.Call(testkit.Reviewer, http.MethodGet, "/procedures/withdrawal/payout_method_new", nil).List(t)
	if len(history) != 1 || history[0]["published_by"] != testkit.OpsAdmin {
		t.Fatalf("history = %v", history)
	}
}

// heldOverLimit is a claimed withdrawal held for withdrawal_above_limit, plus an unverified KYC so
// it has a second reason with no procedure.
func heldOverLimit(env *testkit.Env, customer string, withKYCStop bool) any {
	env.T.Helper()
	c := env.CleanCustomer(customer)
	if withKYCStop {
		env.Exec(`UPDATE customers SET kyc_status = 'pending' WHERE id = $1`, customer)
	}
	id := env.Withdraw(c, 20000)["id"]
	if response := env.Claim(testkit.Reviewer, id); response.Status != http.StatusOK {
		env.T.Fatalf("claim: %d %s", response.Status, response.Body)
	}
	return id
}

func TestTheDeskShowsEachReasonsProcedureAndTheDecisionRecordsIt(t *testing.T) {
	env := testkit.New(t)
	lowerLimit(env, 0, 15000)
	published := publishProcedure(env, testkit.OpsAdmin, "withdrawal_above_limit", 0).JSON(t)
	id := heldOverLimit(env, "c1", true)

	view := env.Call(testkit.Reviewer, http.MethodGet, path(id, "")[:len(path(id, ""))-1], nil).JSON(t)
	shown := map[string]any{}
	for _, entry := range view["procedures"].([]any) {
		e := entry.(map[string]any)
		shown[e["reason_code"].(string)] = e["procedure"]
	}
	if procedure, ok := shown["withdrawal_above_limit"].(map[string]any); !ok || procedure["id"] != published["id"] {
		t.Fatalf("above-limit procedure not shown: %v", shown)
	}
	if procedure, present := shown["kyc_not_verified"]; !present || procedure != nil {
		t.Fatalf("a reason with no procedure must show as none: %v", shown)
	}

	body := map[string]any{
		"outcome": "reject", "recommendation_id": env.RecommendationID(id), "note": "KYC never completed",
		"procedure_version_ids": []any{published["id"]},
	}
	response := env.Call(testkit.Reviewer, http.MethodPost, path(id, "decision"), body)
	if response.Status != http.StatusOK {
		t.Fatalf("decide: %d %s", response.Status, response.Body)
	}
	decision := env.Investigation(id)["decision"].(map[string]any)
	if ids := decision["procedure_version_ids"].([]any); len(ids) != 1 || ids[0] != published["id"] {
		t.Fatalf("decision recorded %v", decision["procedure_version_ids"])
	}
	trail := env.Call(testkit.Compliance, http.MethodGet, fmt.Sprintf("/compliance/withdrawals/%v/audit", id), nil)
	if !strings.Contains(string(trail.Body), `"procedure_version_ids":[`+fmt.Sprint(published["id"])+`]`) {
		t.Fatalf("the audit trail doesn't name the procedure version: %s", trail.Body)
	}
}

func TestADecisionOnAProcedureThatChangedSinceItWasShownIsRefused(t *testing.T) {
	env := testkit.New(t)
	lowerLimit(env, 0, 15000)
	first := publishProcedure(env, testkit.OpsAdmin, "withdrawal_above_limit", 0).JSON(t)
	id := heldOverLimit(env, "c1", false)
	publishProcedure(env, testkit.OpsAdmin, "withdrawal_above_limit", 1)

	body := map[string]any{
		"outcome": "reject", "recommendation_id": env.RecommendationID(id), "note": "Too large",
		"procedure_version_ids": []any{first["id"]},
	}
	response := env.Call(testkit.Reviewer, http.MethodPost, path(id, "decision"), body)
	if response.Status != http.StatusConflict || !slices.Contains(response.ErrorCodes(t), "procedures_changed") {
		t.Fatalf("decide on an old procedure: %d %s", response.Status, response.Body)
	}

	// The database refuses recording a procedure for a reason the decision's recommendation never gave.
	other := publishProcedure(env, testkit.OpsAdmin, "kyc_not_verified", 0).JSON(t)
	delete(body, "procedure_version_ids")
	if response := env.Call(testkit.Reviewer, http.MethodPost, path(id, "decision"), body); response.Status != http.StatusOK {
		t.Fatalf("decide: %d %s", response.Status, response.Body)
	}
	err := env.TryExec(`INSERT INTO decision_procedures (decision_id, procedure_version_id)
		SELECT id, $2 FROM decisions WHERE case_id = $1`, id, other["id"])
	if err == nil {
		t.Fatal("the database recorded a procedure for a reason this case never gave")
	}
}

func TestOpsSeesProcedureCoverageWithMissingOnesFirst(t *testing.T) {
	env := testkit.New(t)
	lowerLimit(env, 0, 15000)
	heldOverLimit(env, "c1", true) // Open, with above-limit and KYC reasons.
	publishProcedure(env, testkit.OpsAdmin, "withdrawal_above_limit", 0)

	coverage := env.Call(testkit.OpsAdmin, http.MethodGet, "/procedures", nil).JSON(t)
	reasons := coverage["reasons"].([]any)
	if coverage["written"] != float64(1) || coverage["missing"] != float64(len(investigation.Catalog)-1) {
		t.Fatalf("written %v, missing %v", coverage["written"], coverage["missing"])
	}
	firstRow := reasons[0].(map[string]any)
	if firstRow["reason_code"] != "kyc_not_verified" || firstRow["procedure"] != nil || firstRow["open_cases"] != float64(1) {
		t.Fatalf("the missing procedure blocking an open case should come first: %v", firstRow)
	}
	lastRow := reasons[len(reasons)-1].(map[string]any)
	if lastRow["reason_code"] != "withdrawal_above_limit" || lastRow["procedure"] == nil {
		t.Fatalf("written ones come last: %v", lastRow)
	}
}

func TestSimilarPastCasesShowHowColleaguesDecidedTheSameReasons(t *testing.T) {
	env := testkit.New(t)
	lowerLimit(env, 0, 15000)
	for i, note := range []string{"Paid out after a call", "Source of funds unclear"} {
		id := heldOverLimit(env, fmt.Sprintf("past%d", i), false)
		outcome := "approve"
		if i == 1 {
			outcome = "reject"
		}
		if response := env.Decide(testkit.Reviewer, id, outcome, note); response.Status != http.StatusOK {
			t.Fatalf("decide: %d %s", response.Status, response.Body)
		}
	}
	id := heldOverLimit(env, "now", false)
	similar := env.Investigation(id)["similar_cases"].([]any)
	if len(similar) != 2 {
		t.Fatalf("similar = %v", similar)
	}
	newest := similar[0].(map[string]any)
	if newest["note"] != "Source of funds unclear" || newest["outcome"] != "reject" ||
		newest["decided_by"] != testkit.Reviewer || newest["shared_reasons"] != float64(1) {
		t.Fatalf("newest similar case = %v", newest)
	}

	// A reason no one has decided yet: none, not an error.
	fresh := testkit.New(t)
	freshID := heldOverLimit(fresh, "c1", true)
	if similar := fresh.Investigation(freshID)["similar_cases"].([]any); len(similar) != 0 {
		t.Fatalf("similar = %v", similar)
	}
}

type failingSuggester struct{}

func (failingSuggester) Name() string { return "test-model" }
func (failingSuggester) Suggest(context.Context, []rules.Section) ([]rules.Match, error) {
	return nil, errors.New("model unavailable")
}

type inventingSuggester struct{}

func (inventingSuggester) Name() string { return "test-model" }
func (inventingSuggester) Suggest(_ context.Context, sections []rules.Section) ([]rules.Match, error) {
	return []rules.Match{
		{SectionIndex: 0, ReasonCode: "approve_everything", Why: "invented"},
		{SectionIndex: 99, ReasonCode: "kyc_not_verified", Why: "no such section"},
		{SectionIndex: 1, ReasonCode: "deposit_charged_back", Why: "real"},
	}, nil
}

const sop = `# Identity checks
If KYC is not complete, ask for ID before any payout.

# Chargebacks
A deposit charged back means the withdrawal waits until the dispute is resolved.

# Lunch rota
Mondays: the risk team orders pizza.`

func suggest(env *testkit.Env, text string) map[string]any {
	env.T.Helper()
	response := env.Call(testkit.OpsAdmin, http.MethodPost, "/procedures/sop-suggestions", map[string]any{"text": text})
	if response.Status != http.StatusOK {
		env.T.Fatalf("suggest: %d %s", response.Status, response.Body)
	}
	return response.JSON(env.T)
}

func mapped(result map[string]any) map[string]string {
	out := map[string]string{}
	for _, section := range result["sections"].([]any) {
		s := section.(map[string]any)
		if code, ok := s["reason_code"].(string); ok {
			out[s["heading"].(string)] = code
		}
	}
	return out
}

func TestSOPSuggestionsNeedAPersonToConfirmAndNeverBlockOnTheModel(t *testing.T) {
	env := testkit.New(t)
	result := suggest(env, sop)
	got := mapped(result)
	if got["Identity checks"] != "kyc_not_verified" || got["Chargebacks"] != "deposit_charged_back" || len(got) != 2 {
		t.Fatalf("keyword suggestions = %v", got)
	}
	if count := env.Scalar(`SELECT count(*) FROM procedure_versions`); count != int64(0) {
		t.Fatal("suggesting published something")
	}

	// Confirming a suggestion publishes it, recording the suggester and the confirming person.
	confirmed := env.Call(testkit.OpsAdmin, http.MethodPost, "/procedures", map[string]any{
		"case_type": "withdrawal", "reason_code": "deposit_charged_back", "based_on_version": 0,
		"verify": "The dispute status.", "where_to_look": "Processor portal.", "what_to_do": "Hold the payout.",
		"escalate_when": "The dispute is lost.", "note": "From the SOP",
		"from_suggestion": map[string]any{"suggested_by": result["suggested_by"], "sop_excerpt": "A deposit charged back..."},
	}).JSON(t)
	if confirmed["source"] != "sop_suggestion" || confirmed["suggested_by"] != "keyword-matcher" || confirmed["published_by"] != testkit.OpsAdmin {
		t.Fatalf("confirmed = %v", confirmed)
	}

	if none := suggest(env, "# Lunch rota\nPizza on Mondays."); none["matched"] != float64(0) || len(none["sections"].([]any)) != 1 {
		t.Fatalf("an SOP with nothing relevant: %v", none)
	}

	down := testkit.New(t, testkit.Options{Suggester: failingSuggester{}})
	fallback := suggest(down, sop)
	if fallback["notice"] == nil || fallback["suggested_by"] != "keyword-matcher" || len(mapped(fallback)) != 2 {
		t.Fatalf("with the model down: %v", fallback)
	}

	inventing := testkit.New(t, testkit.Options{Suggester: inventingSuggester{}})
	if got := mapped(suggest(inventing, sop)); len(got) != 1 || got["Chargebacks"] != "deposit_charged_back" {
		t.Fatalf("invented suggestions must be dropped: %v", got)
	}
}

func TestAutoClearNeedsANamedSignerAndCapsAndIsOffByDefault(t *testing.T) {
	env := testkit.New(t)
	active := env.Call(testkit.OpsAdmin, http.MethodGet, "/policies", nil).JSON(t)["active"].(map[string]any)
	autonomy := active["autonomy"].(map[string]any)
	if autonomy["auto_hold"] != false || autonomy["auto_clear"] != false {
		t.Fatalf("default autonomy = %v", autonomy)
	}
	body := func(a map[string]any) map[string]any {
		return map[string]any{"case_type": "withdrawal", "based_on_version": 0, "note": "level 3",
			"thresholds": thresholds(nil), "autonomy": a}
	}
	unsigned := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", body(map[string]any{
		"auto_clear": true, "auto_clear_max_cents": 50000, "auto_clear_daily_cents": 500000,
	}))
	if unsigned.Status != http.StatusUnprocessableEntity || !slices.Contains(unsigned.ErrorCodes(t), "signer_required") {
		t.Fatalf("unsigned auto-clear: %d %s", unsigned.Status, unsigned.Body)
	}
	uncapped := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", body(map[string]any{"auto_clear": true, "sign": true}))
	if !slices.Contains(uncapped.ErrorCodes(t), "cap_required") {
		t.Fatalf("auto-clear without caps: %d %s", uncapped.Status, uncapped.Body)
	}
	signed := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", body(map[string]any{
		"auto_clear": true, "sign": true, "auto_clear_max_cents": 50000, "auto_clear_daily_cents": 500000,
	}))
	if signed.Status != http.StatusCreated || signed.JSON(t)["autonomy"].(map[string]any)["signed_by"] != testkit.OpsAdmin {
		t.Fatalf("signed auto-clear: %d %s", signed.Status, signed.Body)
	}
	err := env.TryExec(`INSERT INTO policy_versions (case_type, version, label, thresholds, auto_hold_enabled,
		auto_clear_enabled, auto_clear_max_cents, auto_clear_daily_cents, automation_paused, note,
		published_by, published_at) VALUES ('withdrawal', 2, 'withdrawal.v2', '{}', false, true, 100, 100,
		false, 'no signer', 'ops-admin', now())`)
	if err == nil {
		t.Fatal("the database accepted auto-clear without a signer")
	}
}

// Every decision has one approver: a named person, or a signed, unpaused auto-clear policy.
func TestADecisionNeedsAPersonOrASignedPolicyAsItsApprover(t *testing.T) {
	env := testkit.New(t)
	id := env.Withdraw(env.CleanCustomer("c1"), 20000)["id"]
	insert := func(decidedBy, policy any) error {
		return env.TryExec(`INSERT INTO decisions (case_id, outcome, recommendation_id, overrode, decided_by,
			approved_under_policy, decided_at)
			SELECT $1, 'approve', r.id, false, $2, $3, now() FROM recommendations r WHERE r.case_id = $1`,
			id, decidedBy, policy)
	}
	if err := insert(nil, nil); err == nil {
		t.Fatal("a decision with no approver was accepted")
	}
	// A policy with caps but auto-clear off can't approve: the switch, not the caps, decides.
	capsOnly := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", map[string]any{
		"case_type": "withdrawal", "based_on_version": 0, "note": "caps, auto-clear off",
		"thresholds": thresholds(map[string]int64{"large_withdrawal_cents": 9_000_000}),
		"autonomy":   map[string]any{"auto_clear_max_cents": 50000, "auto_clear_daily_cents": 500000},
	})
	if capsOnly.Status != http.StatusCreated {
		t.Fatalf("publish: %d %s", capsOnly.Status, capsOnly.Body)
	}
	plain := env.Scalar(`SELECT id FROM policy_versions WHERE version = 1`)
	if err := insert(nil, plain); err == nil {
		t.Fatal("a policy without auto-clear approved a case")
	}
	signed := env.Call(testkit.OpsAdmin, http.MethodPost, "/policies", map[string]any{
		"case_type": "withdrawal", "based_on_version": 1, "note": "level 3", "thresholds": thresholds(map[string]int64{"large_withdrawal_cents": 9_000_000}),
		"autonomy": map[string]any{"auto_clear": true, "sign": true, "auto_clear_max_cents": 50000, "auto_clear_daily_cents": 500000},
	})
	if signed.Status != http.StatusCreated {
		t.Fatalf("publish: %d %s", signed.Status, signed.Body)
	}
	policy := env.Scalar(`SELECT id FROM policy_versions WHERE version = 2`)
	if err := insert(testkit.Reviewer, policy); err == nil {
		t.Fatal("a decision with two approvers was accepted")
	}
	if err := insert(nil, policy); err != nil {
		t.Fatalf("the signed auto-clear policy couldn't approve a clean case within its caps: %v", err)
	}
}

// The reason codes a procedure may name are exactly the ones the checks give.
func TestTheReasonCodeTableMatchesTheChecksCatalog(t *testing.T) {
	env := testkit.New(t)
	rows, err := env.Pool.Query(context.Background(), `SELECT reason_code FROM reason_codes WHERE case_type = 'withdrawal'`)
	if err != nil {
		t.Fatal(err)
	}
	var stored []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, code)
	}
	var catalog []string
	for _, info := range investigation.Catalog {
		catalog = append(catalog, string(info.Code))
	}
	slices.Sort(stored)
	slices.Sort(catalog)
	if !slices.Equal(stored, catalog) {
		t.Fatalf("reason_codes table %v\ncatalog %v", stored, catalog)
	}
}
