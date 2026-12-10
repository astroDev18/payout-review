package httpapi_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/backtest"
	"payoutreview/internal/testkit"
)

// payoutOptions is the mapping for files written in the template's own column names.
func payoutOptions(changes ...func(map[string]any)) []byte {
	options := map[string]any{
		"columns": map[string]string{
			"withdrawal_id": "withdrawal_id", "customer_id": "customer_id", "payout_method_id": "payout_method_id",
			"amount": "amount", "requested_at": "requested_at", "decision": "decision", "reviewer": "reviewer",
		},
		"decisions":   map[string]string{"Cleared": "approve", "Held": "hold", "Declined": "reject"},
		"amount_unit": "dollars", "date_format": "rfc3339", "minutes_per_case": 6,
	}
	for _, change := range changes {
		change(options)
	}
	body, _ := json.Marshal(options)
	return body
}

const payoutHeader = "withdrawal_id,customer_id,payout_method_id,amount,requested_at,decision,reviewer\n"

// payoutLine is one row for snapshot(id)'s withdrawal wd-1, requested an hour before testkit.Now.
func payoutLine(id, decision string) string {
	return fmt.Sprintf("wd-1,%s,%s-card,$200.00,%s,%s,reviewer-1\n",
		id, id, testkit.Now.Add(-time.Hour).Format(time.RFC3339), decision)
}

func runBacktest(env *testkit.Env, file string, options []byte) testkit.Response {
	env.T.Helper()
	return env.Upload(testkit.OpsAdmin, "/ops/backtests",
		testkit.Part{Name: "file", Body: []byte(file)}, testkit.Part{Name: "options", Body: options})
}

func backtestReport(env *testkit.Env, file string, options []byte) map[string]any {
	env.T.Helper()
	response := runBacktest(env, file, options)
	if response.Status != http.StatusOK {
		env.T.Fatalf("backtest: %d %s", response.Status, response.Body)
	}
	return response.JSON(env.T)
}

func ingestSnapshot(env *testkit.Env, id string, body map[string]any) {
	env.T.Helper()
	if response := env.Call(testkit.Platform, http.MethodPut, "/ingest/customers/"+id, body); response.Status != http.StatusOK {
		env.T.Fatalf("ingest %s: %d %s", id, response.Status, response.Body)
	}
}

func count(env *testkit.Env, sql string) int64 {
	env.T.Helper()
	return env.Scalar(sql).(int64)
}

func TestASnapshotRecordsEachStatusChangeAndWhen(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	ingestSnapshot(env, "c1", body)
	first := `SELECT count(*) FROM status_history WHERE customer_id = 'c1'`
	if n := count(env, first); n != 11 { // kyc, account, 3 deposits, 6 bets.
		t.Fatalf("history rows after the first send: %d, want 11", n)
	}
	ingestSnapshot(env, "c1", body) // Same statuses: nothing new.
	if n := count(env, first); n != 11 {
		t.Fatalf("a resend with no change added history: %d rows", n)
	}

	deposits := body["deposits"].([]map[string]any)
	deposits[0]["status"] = "charged_back"
	deposits[0]["status_since"] = testkit.Now.Add(-10 * day).Format(time.RFC3339)
	body["account_status"] = "on_hold" // No time sent: dated when ingest saw it.
	ingestSnapshot(env, "c1", body)
	since := env.Scalar(`SELECT since FROM status_history WHERE subject = 'deposit' AND status = 'charged_back'`).(time.Time)
	if !since.Equal(testkit.Now.Add(-10 * day)) {
		t.Fatalf("chargeback dated %s, want the time sent", since)
	}
	// Against the database's own clock, which dated it: the host's can drift from the VM's.
	seen := env.Scalar(`SELECT since FROM status_history WHERE subject = 'account' AND status = 'on_hold'`).(time.Time)
	if dbNow := env.Scalar(`SELECT clock_timestamp()`).(time.Time); dbNow.Sub(seen) > time.Minute || seen.After(dbNow) {
		t.Fatalf("a change sent without a time is dated %s, want when ingest saw it", seen)
	}

	deposits[0]["status_since"] = testkit.Now.Add(-400 * day).Format(time.RFC3339) // Before the deposit.
	response := env.Call(testkit.Platform, http.MethodPut, "/ingest/customers/c1", body)
	if response.Status != http.StatusUnprocessableEntity || !strings.Contains(string(response.Body), "deposits[0].status_since") {
		t.Fatalf("a status dated before its row: %d %s", response.Status, response.Body)
	}
}

func TestStatusHistoryIsAppendOnly(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	mustRefuse(t, env.TryExec(`UPDATE status_history SET status = 'settled'`), "append-only")
	mustRefuse(t, env.TryExec(`DELETE FROM status_history`), "append-only")
	mustRefuse(t, env.TryExec(`TRUNCATE status_history`), "append-only")
	if err := env.TryExecAsApp(`UPDATE status_history SET status = 'settled'`); err == nil {
		t.Fatal("the app login could rewrite status history")
	}
}

func TestACleanPastPayoutAgreesAndTheBacktestWritesNothing(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	tables := []string{"cases", "withdrawals", "recommendations", "decisions", "audit_events",
		"ingest_events", "status_history", "policy_versions"}
	before := map[string]int64{}
	for _, table := range tables {
		before[table] = count(env, "SELECT count(*) FROM "+table)
	}
	report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions())
	if report["scored"] != 1.0 || report["agreed"] != 1.0 || report["agreement_percent"] != "100.0%" {
		t.Fatalf("report: %v", report)
	}
	for _, table := range tables {
		if after := count(env, "SELECT count(*) FROM "+table); after != before[table] {
			t.Fatalf("%s went from %d to %d rows", table, before[table], after)
		}
	}
}

// The hindsight test: a chargeback that arrived after the payout must not count against it.
func TestALaterChargebackIsNotCounted(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	ingestSnapshot(env, "c1", body)
	deposit := body["deposits"].([]map[string]any)[2] // The deposit that funds wd-1.
	deposit["status"] = "charged_back"
	deposit["status_since"] = testkit.Now.Add(5 * time.Minute).Format(time.RFC3339)
	ingestSnapshot(env, "c1", body)

	report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions())
	if report["agreed"] != 1.0 {
		t.Fatalf("a chargeback after the request counted against it: %v", report["stricter_cases"])
	}

	// The same chargeback, before the request, does count.
	before := strings.Replace(payoutLine("c1", "Cleared"), testkit.Now.Add(-time.Hour).Format(time.RFC3339),
		testkit.Now.Add(10*time.Minute).Format(time.RFC3339), 1)
	env.Clock.Advance(time.Hour)
	report = backtestReport(env, payoutHeader+before, payoutOptions())
	stricter := report["stricter_cases"].([]any)
	if len(stricter) != 1 || stricter[0].(map[string]any)["recommendation"] != "reject" {
		t.Fatalf("a chargeback before the request was missed: %v", report)
	}
}

func TestAChargebackFirstSentWithItsDateWasSettledBefore(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	deposit := body["deposits"].([]map[string]any)[2]
	deposit["status"] = "charged_back"
	deposit["status_since"] = testkit.Now.Add(20 * time.Minute).Format(time.RFC3339)
	ingestSnapshot(env, "c1", body)
	if report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions()); report["agreed"] != 1.0 {
		t.Fatalf("a chargeback dated after the request counted: %v", report)
	}
}

func TestRowsAndStatusesDatedAfterTheRequestAreLeftOut(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	ingestSnapshot(env, "c1", body)
	later := testkit.Now.Add(2 * day).Format(time.RFC3339)
	body["account_status"] = "closed_for_fraud"
	body["account_status_since"] = later
	body["risk_alerts"] = []map[string]any{{"id": "c1-alert", "kind": "chargeback_ratio", "status": "open", "created_at": later}}
	body["bonuses"] = []map[string]any{{"id": "c1-bonus", "amount_cents": 5000, "wagering_required_cents": 50000,
		"wagered_cents": 0, "status": "active", "granted_at": later}}
	ingestSnapshot(env, "c1", body)
	env.Clock.Advance(3 * day)

	report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions())
	if report["agreed"] != 1.0 {
		t.Fatalf("data dated after the request was used: %v", report["stricter_cases"])
	}
}

func TestAStatusWhoseEarlierValueIsUnknownIsNotScored(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	body["account_status_since"] = testkit.Now.Add(time.Minute).Format(time.RFC3339) // Active only since after the request.
	ingestSnapshot(env, "c1", body)
	report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions())
	notScored := report["not_scored"].([]any)
	if report["scored"] != 0.0 || len(notScored) != 1 || notScored[0].(map[string]any)["code"] != "status_unknown_at_time" {
		t.Fatalf("report: %v", report)
	}
}

func TestACustomerWithNoDataIsReportedNotScoredAsClean(t *testing.T) {
	env := testkit.New(t)
	report := backtestReport(env, payoutHeader+payoutLine("nobody", "Cleared"), payoutOptions())
	notScored := report["not_scored"].([]any)
	if report["scored"] != 0.0 || report["agreed"] != 0.0 || len(notScored) != 1 ||
		notScored[0].(map[string]any)["code"] != "no_customer_data" {
		t.Fatalf("report: %v", report)
	}
	if workload := report["workload"].(map[string]any); workload["would_clear"] != 0.0 {
		t.Fatalf("a customer with no data counted toward auto-clear: %v", workload)
	}
}

func TestLooserCasesComeFirstAndAreCalledOut(t *testing.T) {
	env := testkit.New(t)
	for _, id := range []string{"c1", "c2", "c3"} {
		ingestSnapshot(env, id, snapshot(id))
	}
	file := payoutHeader + strings.Replace(payoutLine("c1", "Held"), "wd-1", "wd-a", 1) +
		strings.Replace(payoutLine("c2", "Declined"), "wd-1", "wd-b", 1) +
		strings.Replace(payoutLine("c3", "Cleared"), "wd-1", "wd-c", 1)
	// Each withdrawal needs its own reserve to pass; give them by renaming wd-1's reference.
	for _, pair := range [][2]string{{"c1", "wd-a"}, {"c2", "wd-b"}, {"c3", "wd-c"}} {
		env.Exec(`UPDATE ledger_entries SET withdrawal_reference = $2 WHERE customer_id = $1 AND withdrawal_reference = 'wd-1'`,
			pair[0], pair[1])
	}
	report := backtestReport(env, file, payoutOptions())
	looser := report["looser_cases"].([]any)
	if report["looser"] != 2.0 || len(looser) != 2 || report["approved_what_a_person_rejected"] != 1.0 {
		t.Fatalf("report: %v", report)
	}
	if first := looser[0].(map[string]any); first["withdrawal_id"] != "wd-b" || first["reviewer_decision"] != "reject" ||
		first["reviewer_word"] != "Declined" || first["reviewer"] != "reviewer-1" {
		t.Fatalf("approving what a person rejected isn't listed first: %v", looser)
	}
	workload := report["workload"].(map[string]any)
	if workload["would_clear"] != 3.0 || workload["cleared_agreed"] != 1.0 || workload["cleared_looser"] != 2.0 ||
		workload["hours_saved"] != "0.1" {
		t.Fatalf("only clears a reviewer also approved count as savings: %v", workload)
	}
	if !strings.Contains(workload["formula"].(string), "1 cases cleared that your reviewers also approved × 6 minutes") {
		t.Fatalf("formula: %v", workload["formula"])
	}
}

func TestEachDisagreementShowsTheChecksBehindIt(t *testing.T) {
	env := testkit.New(t)
	body := snapshot("c1")
	body["kyc_status"] = "pending"
	ingestSnapshot(env, "c1", body)
	report := backtestReport(env, payoutHeader+payoutLine("c1", "Cleared"), payoutOptions())
	stricter := report["stricter_cases"].([]any)
	if len(stricter) != 1 {
		t.Fatalf("report: %v", report)
	}
	reason := stricter[0].(map[string]any)["reasons"].([]any)[0].(map[string]any)
	if reason["code"] != "kyc_not_verified" || reason["check"] != "account_standing" || reason["hard_stop"] != true {
		t.Fatalf("reason: %v", reason)
	}
}

func TestEveryBadRowIsReportedAtOnceAndGoodRowsAreStillScored(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	at := testkit.Now.Add(-time.Hour).Format(time.RFC3339)
	file := payoutHeader + payoutLine("c1", "Cleared") +
		"wd-2,c1,c1-card,12.345," + at + ",Cleared,r\n" + // Three decimals.
		"wd-3,c1,c1-card,$80.00,yesterday,Maybe,r\n" + // Bad date and an unmapped decision.
		"wd-4,c1,c1-card,\n" + // Too few columns.
		"wd-5,c1,c1-card,$80.00," + testkit.Now.Add(day).Format(time.RFC3339) + ",Cleared,r\n" // In the future.
	report := backtestReport(env, file, payoutOptions())
	var got []string
	for _, p := range report["row_problems"].([]any) {
		problem := p.(map[string]any)
		got = append(got, fmt.Sprintf("%v:%v:%v", problem["row"], problem["column"], problem["code"]))
	}
	want := "3:amount:invalid_amount 4:requested_at:invalid_date 4:decision:unmapped_decision 5::wrong_column_count 6:requested_at:future_date"
	if strings.Join(got, " ") != want {
		t.Fatalf("problems: %s\nwant:     %s", strings.Join(got, " "), want)
	}
	if report["scored"] != 1.0 || report["bad_row_count"] != 5.0 || report["rows_in_file"] != 5.0 {
		t.Fatalf("the good row wasn't scored alongside the bad ones: %v", report)
	}
}

func TestDuplicateWithdrawalsAreFlaggedAndScoredOnce(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	line := payoutLine("c1", "Cleared")
	report := backtestReport(env, payoutHeader+line+line+payoutLine("c1", "Held"), payoutOptions())
	duplicates := report["duplicates"].([]any)
	if report["scored"] != 1.0 || len(duplicates) != 1 {
		t.Fatalf("report: %v", report)
	}
	d := duplicates[0].(map[string]any)
	if fmt.Sprint(d["rows"]) != "[2 3 4]" || d["conflicting"] != true {
		t.Fatalf("duplicate: %v", d)
	}
}

func TestTheMappingMustCoverEveryDecisionAndStateEveryFormat(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	file := payoutHeader + payoutLine("c1", "Cleared")
	cases := []struct {
		name   string
		change func(map[string]any)
		field  string
	}{
		{"a decision mapped to nonsense", func(o map[string]any) { o["decisions"] = map[string]string{"Cleared": "maybe"} }, "options.decisions.Cleared"},
		{"no date format", func(o map[string]any) { delete(o, "date_format") }, "options.date_format"},
		{"local dates without a zone", func(o map[string]any) { o["date_format"] = "iso_local" }, "options.time_zone"},
		{"a zone for dates that carry their own", func(o map[string]any) { o["time_zone"] = "UTC" }, "options.time_zone"},
		{"an unknown zone", func(o map[string]any) { o["date_format"], o["time_zone"] = "iso_local", "Mars/Olympus" }, "options.time_zone"},
		{"no amount unit", func(o map[string]any) { delete(o, "amount_unit") }, "options.amount_unit"},
		{"no minutes per case", func(o map[string]any) { delete(o, "minutes_per_case") }, "options.minutes_per_case"},
		{"a column the file lacks", func(o map[string]any) { o["columns"].(map[string]string)["amount"] = "Amount USD" }, "options.columns.amount"},
		{"a required column left out", func(o map[string]any) { delete(o["columns"].(map[string]string), "decision") }, "options.columns.decision"},
	}
	for _, c := range cases {
		response := runBacktest(env, file, payoutOptions(c.change))
		if response.Status != http.StatusUnprocessableEntity || !strings.Contains(string(response.Body), `"field":"`+c.field+`"`) {
			t.Errorf("%s: %d %s", c.name, response.Status, response.Body)
		}
	}
	// Words differ from the template's: the mapping, not the file, says what they mean.
	renamed := strings.Replace(file, "Cleared", "  APPROVED ", 1)
	options := payoutOptions(func(o map[string]any) { o["decisions"] = map[string]string{"approved": "approve"} })
	if report := backtestReport(env, renamed, options); report["agreed"] != 1.0 {
		t.Fatalf("a mapped synonym wasn't used: %v", report)
	}
}

func TestLocalDatesUseTheStatedZoneAndRefuseAClockChange(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	local := testkit.Now.Add(-time.Hour).In(time.FixedZone("CST", -6*3600)).Format("01/02/2006 15:04")
	file := payoutHeader + "wd-1,c1,c1-card,$200.00," + local + ",Cleared,r\n" +
		"wd-2,c1,c1-card,$200.00,11/1/2026 01:30,Cleared,r\n" + // Happens twice in Chicago.
		"wd-3,c1,c1-card,$200.00,3/8/2026 02:30,Cleared,r\n" // Never happens in Chicago.
	options := payoutOptions(func(o map[string]any) { o["date_format"], o["time_zone"] = "us_24h", "America/Chicago" })
	report := backtestReport(env, file, options)
	var codes []string
	for _, p := range report["row_problems"].([]any) {
		codes = append(codes, p.(map[string]any)["code"].(string))
	}
	if report["agreed"] != 1.0 || strings.Join(codes, ",") != "ambiguous_time,nonexistent_time" {
		t.Fatalf("agreed %v, problems %v", report["agreed"], report["row_problems"])
	}
}

func TestEmptyHeaderOnlyAndOversizeFilesAreRefused(t *testing.T) {
	env := testkit.New(t)
	cases := map[string]string{
		"":                          "empty_file",
		payoutHeader:                "no_rows",
		"a,a\n1,2\n":                "duplicate_header",
		"\"unterminated,b\n1,2\n":   "not_csv",
		strings.Repeat("x", 26<<20): "file_too_large",
	}
	for file, code := range cases {
		response := runBacktest(env, file, payoutOptions())
		if response.Status != http.StatusUnprocessableEntity || !strings.Contains(string(response.Body), code) {
			t.Errorf("%s: %d %.200s", code, response.Status, response.Body)
		}
	}
	if response := env.Upload(testkit.OpsAdmin, "/ops/backtests", testkit.Part{Name: "file", Body: []byte(payoutHeader)}); response.Status != http.StatusUnprocessableEntity ||
		!strings.Contains(string(response.Body), "part_required") {
		t.Errorf("missing options: %d %s", response.Status, response.Body)
	}
}

func TestOnlyOpsMayRunBacktests(t *testing.T) {
	env := testkit.New(t)
	for _, user := range []string{testkit.Reviewer, testkit.Compliance, testkit.Support, testkit.Platform} {
		response := env.Upload(user, "/ops/backtests",
			testkit.Part{Name: "file", Body: []byte(payoutHeader)}, testkit.Part{Name: "options", Body: payoutOptions()})
		if response.Status != http.StatusForbidden {
			t.Errorf("%s: %d", user, response.Status)
		}
	}
}

func TestTheDownloadHasEveryRow(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	file := payoutHeader + payoutLine("c1", "Cleared") + "=cmd|calc,c9,c9-card,$1.00," +
		testkit.Now.Add(-time.Hour).Format(time.RFC3339) + ",Held,r\n" + "wd-9,c1,c1-card,1.234,x,Held,r\n"
	response := env.Upload(testkit.OpsAdmin, "/ops/backtests?format=csv",
		testkit.Part{Name: "file", Body: []byte(file)}, testkit.Part{Name: "options", Body: payoutOptions()})
	if response.Status != http.StatusOK || response.Header.Get("Content-Type") != "text/csv; charset=utf-8" {
		t.Fatalf("download: %d %s", response.Status, response.Header)
	}
	records, err := csv.NewReader(strings.NewReader(string(response.Body))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	// The bad row has two bad cells, so two lines.
	if len(records) != 5 || records[1][7] != "agree" || records[2][7] != "not_scored" || records[3][7] != "bad_row" ||
		records[4][9] != "invalid_date" {
		t.Fatalf("rows: %v", records)
	}
	if records[2][1] != "'=cmd|calc" {
		t.Fatalf("a formula from the upload reached the download unescaped: %q", records[2][1])
	}
}

func TestTheColumnsStepSuggestsAMappingForTheMessyExport(t *testing.T) {
	env := testkit.New(t)
	file := "Txn ID,Player ID,Payment Method ID,Amount (USD),Request Time,Review Decision,Analyst\n" +
		"w1,c1,m1,\"$1,200.00\",10/04/2026 14:30,Approved,ana\nw2,c1,m1,$80,10/05/2026 09:00,Denied,ana\n" +
		"w3,c1,m1,$80,10/05/2026 09:00,Kicked upstairs,ana\n"
	response := env.Upload(testkit.OpsAdmin, "/ops/backtests/columns", testkit.Part{Name: "file", Body: []byte(file)})
	if response.Status != http.StatusOK {
		t.Fatalf("columns: %d %s", response.Status, response.Body)
	}
	columns := response.JSON(t)
	suggested := columns["suggested"].(map[string]any)
	if suggested["withdrawal_id"] != "Txn ID" || suggested["customer_id"] != "Player ID" ||
		suggested["decision"] != "Review Decision" || suggested["reviewer"] != "Analyst" {
		t.Fatalf("suggested: %v", suggested)
	}
	words := columns["words"].([]any)
	if len(words) != 3 || words[0].(map[string]any)["suggested"] != "approve" ||
		words[1].(map[string]any)["suggested"] != "reject" || words[2].(map[string]any)["suggested"] != nil {
		t.Fatalf("words: %v", words)
	}
}

// The sample that ships with the product reproduces its expected report exactly.
func TestTheSampleFilesReproduceTheirExpectedReport(t *testing.T) {
	env := testkit.New(t)
	if _, err := backtest.SeedSample(context.Background(), env.AppPool, testkit.Platform); err != nil {
		t.Fatal(err)
	}
	if seeded, err := backtest.SeedSample(context.Background(), env.AppPool, testkit.Platform); err != nil || seeded != 0 {
		t.Fatalf("seeding twice added %d customers (%v)", seeded, err)
	}
	raw, err := os.ReadFile("../backtest/sample/expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected struct {
		PayoutOptions         json.RawMessage   `json:"payout_options"`
		ReconciliationOptions json.RawMessage   `json:"reconciliation_options"`
		Recommendations       map[string]string `json:"recommendations"`
		Payouts               map[string]any    `json:"payouts"`
		Reconciliation        map[string]any    `json:"reconciliation"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	payouts, _ := backtest.Sample("payouts.csv")
	report := backtestReport(env, string(payouts), expected.PayoutOptions)
	for key, field := range map[string]string{"rows_in_file": "rows_in_file", "scored": "scored", "agreed": "agreed",
		"not_scored": "not_scored_count", "bad_rows": "bad_row_count"} {
		if report[field] != expected.Payouts[key] {
			t.Errorf("%s: got %v, want %v", field, report[field], expected.Payouts[key])
		}
	}
	if len(report["duplicates"].([]any)) != 1 || report["workload"].(map[string]any)["hours_saved"] != expected.Payouts["hours_saved"] {
		t.Errorf("duplicates %v, workload %v", report["duplicates"], report["workload"])
	}

	response := env.Upload(testkit.OpsAdmin, "/ops/backtests?format=csv",
		testkit.Part{Name: "file", Body: payouts}, testkit.Part{Name: "options", Body: expected.PayoutOptions})
	records, _ := csv.NewReader(strings.NewReader(string(response.Body))).ReadAll()
	for _, r := range records[1:] {
		if want, ok := expected.Recommendations[r[1]]; ok && r[7] != "not_scored" && r[6] != want {
			t.Errorf("%s: recommended %s, want %s (%s)", r[1], r[6], want, r[9])
		}
	}

	declines, _ := backtest.Sample("declines.csv")
	tracker, _ := backtest.Sample("tracker.csv")
	response = env.Upload(testkit.OpsAdmin, "/ops/backtests/reconciliation", testkit.Part{Name: "declines", Body: declines},
		testkit.Part{Name: "tracker", Body: tracker}, testkit.Part{Name: "options", Body: expected.ReconciliationOptions})
	if response.Status != http.StatusOK {
		t.Fatalf("reconciliation: %d %s", response.Status, response.Body)
	}
	got := response.JSON(t)
	for key, want := range expected.Reconciliation {
		if got[key] != want {
			t.Errorf("reconciliation %s: got %v, want %v", key, got[key], want)
		}
	}
	if !strings.Contains(got["formula"].(string), "matched rows × 4 minutes per row ÷ 60") {
		t.Errorf("formula: %v", got["formula"])
	}
}

func TestReconciliationRefusesUnmappedStatusesAndCountsADuplicateOnce(t *testing.T) {
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	declines := "ref,amount\nc1-deposit-1,$500.00\nc1-deposit-1,$500.00\nc1-deposit-2,$499.00\nnope,$1.00\nc1-deposit-3,$500.00\n"
	tracker := "ref,status\nc1-deposit-3,Closed\nold-1,Open\nold-2,Wat\n"
	refused := env.Upload(testkit.OpsAdmin, "/ops/backtests/reconciliation", testkit.Part{Name: "declines", Body: []byte(declines)},
		testkit.Part{Name: "tracker", Body: []byte(tracker)}, testkit.Part{Name: "options", Body: reconcileOptions()})
	if refused.Status != http.StatusUnprocessableEntity || !strings.Contains(string(refused.Body), `Not mapped: \"Wat\"`) {
		t.Fatalf("an unmapped tracker status: %d %s", refused.Status, refused.Body)
	}
	tracker = strings.Replace(tracker, "old-2,Wat\n", "old-2,Open\n,Open\n", 1) // A row with no reference: a bad cell.
	response := env.Upload(testkit.OpsAdmin, "/ops/backtests/reconciliation", testkit.Part{Name: "declines", Body: []byte(declines)},
		testkit.Part{Name: "tracker", Body: []byte(tracker)}, testkit.Part{Name: "options", Body: reconcileOptions()})
	if response.Status != http.StatusOK {
		t.Fatalf("%d %s", response.Status, response.Body)
	}
	r := response.JSON(t)
	got := fmt.Sprintf("matched=%v unmatched=%v resolved=%v tracker_only=%v hours=%v bad=%v dups=%d",
		r["matched"], r["unmatched"], r["already_resolved"], r["tracker_only"], r["hours_saved"], r["bad_row_count"],
		len(r["duplicate_declines"].([]any)))
	if want := "matched=1 unmatched=2 resolved=1 tracker_only=2 hours=0.5 bad=1 dups=1"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	codes := []string{}
	for _, u := range r["unmatched_rows"].([]any) {
		codes = append(codes, u.(map[string]any)["code"].(string))
	}
	if strings.Join(codes, ",") != "amount_differs,no_deposit" {
		t.Fatalf("unmatched: %v", codes)
	}
}

func reconcileOptions() []byte {
	options, _ := json.Marshal(map[string]any{
		"decline_columns": map[string]string{"reference": "ref", "amount": "amount"},
		"tracker_columns": map[string]string{"reference": "ref", "status": "status"},
		"statuses":        map[string]string{"closed": "resolved", "open": "open"},
		"amount_unit":     "dollars", "minutes_per_row": 30,
	})
	return options
}

func TestFiftyThousandRowsFinishInUnderAMinute(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	env := testkit.New(t)
	ingestSnapshot(env, "c1", snapshot("c1"))
	// 10,000 customers cloned from c1 in SQL, five payouts each.
	clone := func(table, columns, values string) {
		env.Exec(fmt.Sprintf(`INSERT INTO %s (%s) SELECT %s FROM %s src, generate_series(1, 10000) n
			WHERE src.customer_id = 'c1'`, table, columns, values, table))
	}
	env.Exec(`INSERT INTO customers (id, full_name, kyc_status, account_status, balance_cents, created_at)
		SELECT 'p' || n, full_name, kyc_status, account_status, balance_cents, created_at
		FROM customers, generate_series(1, 10000) n WHERE id = 'c1'`)
	clone("payment_methods", "id, customer_id, kind, holder_name, holder_type, fingerprint, ownership_verified, created_at",
		"'p' || n || '-card', 'p' || n, kind, holder_name, holder_type, 'p' || n || '-fp', ownership_verified, created_at")
	clone("deposits", "id, customer_id, payment_method_id, amount_cents, status, created_at",
		"'p' || n || src.id, 'p' || n, 'p' || n || '-card', amount_cents, status, created_at")
	clone("bets", "id, customer_id, stake_cents, status, placed_at", "'p' || n || src.id, 'p' || n, stake_cents, status, placed_at")
	clone("ledger_entries", "customer_id, kind, amount_cents, withdrawal_reference, created_at",
		"'p' || n, kind, amount_cents, CASE WHEN withdrawal_reference = 'wd-1' THEN 'p' || n || '-wd' END, created_at")
	clone("status_history", "customer_id, subject, subject_id, status, since",
		"'p' || n, subject, CASE WHEN subject IN ('kyc', 'account') THEN 'p' || n ELSE 'p' || n || subject_id END, status, since")

	var file strings.Builder
	file.WriteString(payoutHeader)
	at := testkit.Now.Add(-time.Hour).Format(time.RFC3339)
	for n := 1; n <= backtest.MaxRows; n++ {
		customer := (n-1)%10000 + 1
		fmt.Fprintf(&file, "p%d-wd%d,p%d,p%d-card,$200.00,%s,Cleared,r\n", customer, n, customer, customer, at)
	}
	started := time.Now()
	report := backtestReport(env, file.String(), payoutOptions())
	elapsed := time.Since(started)
	if report["scored"] != float64(backtest.MaxRows) {
		t.Fatalf("scored %v of %d", report["scored"], backtest.MaxRows)
	}
	t.Logf("%d rows in %s", backtest.MaxRows, elapsed.Round(time.Millisecond))
	if elapsed > time.Minute {
		t.Fatalf("took %s, over a minute", elapsed)
	}
}
