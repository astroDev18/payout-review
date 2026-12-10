package httpapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"payoutreview/internal/alerts"
	"payoutreview/internal/testkit"
)

func alertBody(sourceID, kind, customer, title string) map[string]any {
	return map[string]any{
		"source": "sumsub", "source_id": sourceID, "kind": kind, "customer_id": customer,
		"title": title, "details": map[string]any{"score": 0.91}, "occurred_at": testkit.Now.Add(-time.Minute).Format(time.RFC3339),
	}
}

func sentAlert(env *testkit.Env, body map[string]any) map[string]any {
	env.T.Helper()
	response := env.Alert(body)
	if response.Status != http.StatusCreated && response.Status != http.StatusOK {
		env.T.Fatalf("alert: %d %s", response.Status, response.Body)
	}
	return response.JSON(env.T)
}

// reasonCodes lists every reason on a withdrawal's latest recommendation.
func reasonCodes(env *testkit.Env, id string) []string {
	env.T.Helper()
	var codes []string
	recommendation := env.Investigation(id)["recommendation"].(map[string]any)
	for _, check := range recommendation["checks"].([]any) {
		for _, reason := range check.(map[string]any)["reasons"].([]any) {
			codes = append(codes, reason.(map[string]any)["code"].(string))
		}
	}
	return codes
}

// closeAlert claims an alert case as the user and closes it with an outcome and a note.
func closeAlert(env *testkit.Env, user, id, outcome string) testkit.Response {
	env.T.Helper()
	if response := env.Call(user, http.MethodPost, "/cases/"+id+"/claim", nil); response.Status != http.StatusOK {
		env.T.Fatalf("claim alert: %d %s", response.Status, response.Body)
	}
	return env.Call(user, http.MethodPost, "/cases/"+id+"/resolve", map[string]any{"outcome": outcome, "note": "Checked the KYC file; documents match."})
}

func TestAnAlertOpensACaseAndAResendIsADuplicate(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	body := alertBody("ss-1", "kyc_mismatch", "c1", "Name on ID differs from account")
	first := env.Alert(body)
	if first.Status != http.StatusCreated {
		t.Fatalf("first: %d %s", first.Status, first.Body)
	}
	ack := first.JSON(t)
	if ack["outcome"] != "opened" || ack["severity"] != "high" || ack["recognised"] != true || ack["count"] != float64(1) {
		t.Fatalf("ack %v", ack)
	}
	if again := sentAlert(env, body); again["outcome"] != "duplicate" || again["case_id"] != ack["case_id"] {
		t.Fatalf("resend %v", again)
	}
	body["title"] = "Name on ID differs from account (second document)"
	if changed := sentAlert(env, body); changed["outcome"] != "updated" || changed["count"] != float64(1) {
		t.Fatalf("changed %v", changed)
	}
	if n := env.Scalar(`SELECT count(*) FROM cases WHERE case_type = 'alert'`); n != int64(1) {
		t.Fatalf("cases %v", n)
	}
	if n := env.Scalar(`SELECT count(*) FROM alert_events WHERE case_id = $1`, ack["case_id"]); n != int64(2) {
		t.Fatalf("events %v (a duplicate adds none, an update adds one)", n)
	}
}

// Unsigned, wrongly signed, stale and malformed webhooks are refused, and each is counted on the
// intake page.
func TestARefusedAlertIsCountedOnTheIntakePage(t *testing.T) {
	env := testkit.New(t)
	body := []byte(`{"source":"sumsub","source_id":"x","kind":"kyc_mismatch","title":"t","occurred_at":"2026-11-25T14:00:00Z"}`)
	if r := env.AlertSigned(body, ""); r.Status != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", r.Status)
	}
	if r := env.AlertSigned(body, alerts.Sign([]byte("another-key-that-is-long-enough-to-pass"), body, env.Clock.Now())); r.Status != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d", r.Status)
	}
	if r := env.AlertSigned(body, alerts.Sign(testkit.ProviderSecret, body, env.Clock.Now().Add(-time.Hour))); r.Status != http.StatusUnauthorized {
		t.Fatalf("stale: %d", r.Status)
	}
	bad := []byte(`{"source":"sumsub","source_id":"x","kind":"","title":"t"}`)
	if r := env.AlertSigned(bad, alerts.Sign(testkit.ProviderSecret, bad, env.Clock.Now())); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("malformed: %d %s", r.Status, r.Body)
	}
	intake := env.Call(testkit.OpsAdmin, http.MethodGet, "/alerts/intake", nil).JSON(t)
	refused := map[string]float64{}
	for _, row := range intake["refusals"].([]any) {
		r := row.(map[string]any)
		refused[r["reason"].(string)] += r["refused"].(float64)
	}
	if refused["unsigned"] != 1 || refused["bad_signature"] != 2 || refused["malformed"] != 1 {
		t.Fatalf("refusals %v", refused)
	}
	if n := env.Scalar(`SELECT count(*) FROM cases`); n != int64(0) {
		t.Fatalf("a refused alert opened a case: %v", n)
	}
}

func TestAnUnknownKindStillOpensACaseAtHighSeverity(t *testing.T) {
	env := testkit.New(t)
	ack := sentAlert(env, alertBody("x-1", "Chip Dumping", "c9", "Suspected chip dumping at table 4"))
	if ack["outcome"] != "opened" || ack["recognised"] != false || ack["severity"] != "high" || ack["kind"] != "chip_dumping" {
		t.Fatalf("unknown kind %v", ack)
	}
	detail := env.Call(testkit.OpsAdmin, http.MethodGet, "/cases/"+ack["case_id"].(string), nil).JSON(t)["alert"].(map[string]any)
	if detail["reason_key"] != alerts.KindUnrecognised || detail["item"].(map[string]any)["kind_title"] != alerts.KindTitle(alerts.KindUnrecognised) {
		t.Fatalf("detail %v", detail["item"])
	}
}

// A hundred copies of one alert in a minute, each with its own ID: one case with a count.
func TestABurstOfOneAlertIsOneCaseWithACount(t *testing.T) {
	env := testkit.New(t)
	var last map[string]any
	for i := range 100 {
		last = sentAlert(env, alertBody(fmt.Sprintf("burst-%03d", i), "velocity", "c1", "10 deposits in 5 minutes"))
		env.Clock.Advance(500 * time.Millisecond)
	}
	if last["outcome"] != "grouped" || last["count"] != float64(100) {
		t.Fatalf("after the burst %v", last)
	}
	if n := env.Scalar(`SELECT count(*) FROM cases WHERE case_type = 'alert'`); n != int64(1) {
		t.Fatalf("cases %v", n)
	}
	items := env.Call(testkit.Reviewer, http.MethodGet, "/alerts", nil).JSON(t)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["count"] != float64(100) {
		t.Fatalf("queue %v", items)
	}
}

// Most severe first, then oldest; each severity has an SLA and the queue flags what's past it.
func TestTheTriageQueueSortsBySeverityThenAgeWithAnSLA(t *testing.T) {
	env := testkit.New(t)
	sentAlert(env, alertBody("a", "velocity", "c1", "low, oldest"))
	env.Clock.Advance(time.Minute)
	sentAlert(env, alertBody("b", "geolocation", "c2", "medium"))
	env.Clock.Advance(time.Minute)
	sentAlert(env, alertBody("c", "self_exclusion", "c3", "critical, newest"))
	env.Clock.Advance(time.Minute)
	sentAlert(env, alertBody("d", "prohibited_service", "c4", "critical, newer still"))
	env.Clock.Advance(40 * time.Minute) // Past the 30-minute critical SLA only.
	items := env.Call(testkit.Reviewer, http.MethodGet, "/alerts", nil).JSON(t)["items"].([]any)
	var order []string
	var overdue []bool
	for _, item := range items {
		i := item.(map[string]any)
		order = append(order, i["title"].(string))
		overdue = append(overdue, i["overdue"].(bool))
	}
	if !slices.Equal(order, []string{"critical, newest", "critical, newer still", "medium", "low, oldest"}) {
		t.Fatalf("order %v", order)
	}
	if !slices.Equal(overdue, []bool{true, true, false, false}) {
		t.Fatalf("overdue %v", overdue)
	}
}

// An open alert holds the customer's withdrawals through the risk-alerts check; closing it
// re-runs the check and the hold lifts.
func TestAnOpenAlertHoldsWithdrawalsUntilItCloses(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	withdrawal := env.Withdraw(c, 5000)["id"].(string)
	if slices.Contains(reasonCodes(env, withdrawal), "open_risk_alert") {
		t.Fatal("held before any alert")
	}
	ack := sentAlert(env, alertBody("geo-1", "geolocation", "c1", "Login from a blocked state"))
	if ack["withdrawals_rechecked"] != float64(1) || !slices.Contains(reasonCodes(env, withdrawal), "open_risk_alert") {
		t.Fatalf("not held by the open alert: %v %v", ack, reasonCodes(env, withdrawal))
	}
	if r := closeAlert(env, testkit.Reviewer, ack["case_id"].(string), "dismissed"); r.Status != http.StatusOK {
		t.Fatalf("close: %d %s", r.Status, r.Body)
	}
	if slices.Contains(reasonCodes(env, withdrawal), "open_risk_alert") {
		t.Fatal("still held after the alert closed")
	}
}

func TestClosingAnAlertNeedsAnOutcomeAndANote(t *testing.T) {
	env := testkit.New(t)
	id := sentAlert(env, alertBody("k-1", "kyc_mismatch", "c1", "t"))["case_id"].(string)
	env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+id+"/claim", nil)
	r := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+id+"/resolve", map[string]any{"outcome": "actioned", "note": " "})
	if r.Status != http.StatusUnprocessableEntity || !slices.Contains(r.ErrorCodes(t), "note_required") {
		t.Fatalf("no note: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.Reviewer2, http.MethodPost, "/cases/"+id+"/resolve", map[string]any{"outcome": "actioned", "note": "x"}); r.Status != http.StatusConflict && r.Status != http.StatusNotFound {
		t.Fatalf("closed by someone else: %d %s", r.Status, r.Body)
	}
}

// An alert for a customer not on file yet: the case opens with the operator's customer ID and is
// linked to the customer when they arrive.
func TestAnAlertBeforeItsCustomerIsLinkedWhenTheyArrive(t *testing.T) {
	env := testkit.New(t)
	ack := sentAlert(env, alertBody("early-1", "account_closure", "later", "Customer asked to close"))
	id := ack["case_id"].(string)
	if v := env.Scalar(`SELECT customer_id FROM cases WHERE id = $1`, id); v != nil {
		t.Fatalf("linked before the customer exists: %v", v)
	}
	result := ingest(env, "later", snapshot("later"))
	if result.Status != http.StatusOK || result.JSON(t)["alerts_linked"] != float64(1) {
		t.Fatalf("ingest %d %s", result.Status, result.Body)
	}
	if v := env.Scalar(`SELECT customer_id FROM cases WHERE id = $1`, id); v != "later" {
		t.Fatalf("not linked: %v", v)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'customer_linked'`, id); n != int64(1) {
		t.Fatalf("link not audited: %v", n)
	}
}

// The alert again after its case closed: the case reopens, audited, and needs a new outcome.
func TestAnAlertAfterItsCaseClosedReopensIt(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	body := alertBody("re-1", "failed_redemption", "c1", "Redemption failed twice")
	id := sentAlert(env, body)["case_id"].(string)
	if r := closeAlert(env, testkit.Reviewer, id, "actioned"); r.Status != http.StatusOK {
		t.Fatalf("close: %d %s", r.Status, r.Body)
	}
	body["title"] = "Redemption failed a third time"
	if ack := sentAlert(env, body); ack["outcome"] != "reopened" {
		t.Fatalf("resend after close %v", ack)
	}
	if env.Status(id) != "open" || env.Scalar(`SELECT opening FROM cases WHERE id = $1`, id) != int32(2) {
		t.Fatalf("status %s", env.Status(id))
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'reopened'`, id); n != int64(1) {
		t.Fatalf("reopen not audited: %v", n)
	}
	// The first opening's resolution can't close the second.
	env.Exec(`UPDATE cases SET status = 'triaging', assignee_id = 'reviewer-1' WHERE id = $1`, id)
	if err := env.TryExec(`UPDATE cases SET status = 'actioned' WHERE id = $1`, id); err == nil {
		t.Fatal("closed by the first opening's resolution")
	}
}

// Slack: a message in the channel is an alert; one no pattern reads is an "unparsed alert",
// never dropped; an edit is recorded; a deletion never deletes the case; the outcome is posted
// back to the thread, retried while Slack is down.
func TestSlackMessagesBecomeAlertsAndOutcomesGoBackToTheThread(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c7")
	parsed := env.Slack(alerts.SlackMessage{TS: "1764079200.000100", User: "U1", Text: "[KYC mismatch] customer c7: passport name differs"})
	ack := parsed.JSON(t)
	alert := ack["alert"].(map[string]any)
	if parsed.Status != http.StatusOK || ack["outcome"] != "opened" || alert["kind"] != "kyc_mismatch" {
		t.Fatalf("parsed: %d %v", parsed.Status, ack)
	}
	id := alert["case_id"].(string)
	unparsed := env.Slack(alerts.SlackMessage{TS: "1764079201.000100", User: "U1", Text: "anyone seen weird logins today??"}).JSON(t)
	if a := unparsed["alert"].(map[string]any); unparsed["outcome"] != "opened" || a["severity"] != "high" || a["recognised"] != false {
		t.Fatalf("unparsed %v", unparsed)
	}
	if r := env.Slack(alerts.SlackMessage{TS: "1764079202.000100", ThreadTS: "1764079200.000100", User: "U2", Text: "on it"}).JSON(t); r["outcome"] != "ignored" {
		t.Fatalf("thread reply %v", r)
	}
	edited := env.Slack(alerts.SlackMessage{Subtype: "message_changed", TS: "1764079203.000100",
		Message: &alerts.SlackMessage{TS: "1764079200.000100", User: "U1", Text: "[KYC mismatch] customer c7: passport name and DOB differ"}}).JSON(t)
	if edited["outcome"] != "edited" {
		t.Fatalf("edit %v", edited)
	}
	if deleted := env.Slack(alerts.SlackMessage{Subtype: "message_deleted", TS: "1764079204.000100", DeletedTS: "1764079200.000100"}).JSON(t); deleted["outcome"] != "deleted" {
		t.Fatalf("delete %v", deleted)
	}
	if env.Status(id) != "open" {
		t.Fatalf("a deleted message closed its case: %s", env.Status(id))
	}
	if events := env.Scalar(`SELECT string_agg(event, ',' ORDER BY id) FROM alert_events WHERE case_id = $1`, id); events != "raised,edited,deleted" {
		t.Fatalf("events %v", events)
	}
	if r := closeAlert(env, testkit.Reviewer, id, "actioned"); r.Status != http.StatusOK {
		t.Fatalf("close: %d %s", r.Status, r.Body)
	}
	slack := &alerts.Simulator{}
	slack.SetDown(true)
	if sent, failed := env.DeliverSlack(slack); sent != 0 || failed != 1 {
		t.Fatalf("while down: sent %d failed %d", sent, failed)
	}
	intake := env.Call(testkit.OpsAdmin, http.MethodGet, "/alerts/intake", nil).JSON(t)["slack"].(map[string]any)
	if intake["pending"] != float64(1) || intake["last_error"] == nil {
		t.Fatalf("lag not shown: %v", intake)
	}
	slack.SetDown(false)
	if sent, _ := env.DeliverSlack(slack); sent != 0 {
		t.Fatal("retried before its backoff")
	}
	env.Clock.Advance(alerts.Backoff(1) + time.Second)
	if sent, _ := env.DeliverSlack(slack); sent != 1 {
		t.Fatal("not sent once Slack was back")
	}
	posts := slack.Posts()
	if len(posts) != 1 || posts[0].ThreadTS != "1764079200.000100" || !strings.Contains(posts[0].Text, "actioned") {
		t.Fatalf("posts %v", posts)
	}
}

func TestSlackEventsNeedSlacksSignature(t *testing.T) {
	env := testkit.New(t)
	request, _ := http.NewRequest(http.MethodPost, env.Server.URL+"/slack/events", strings.NewReader(`{"type":"event_callback"}`))
	request.Header.Set("X-Slack-Request-Timestamp", fmt.Sprint(env.Clock.Now().Unix()))
	request.Header.Set("X-Slack-Signature", "v0=00")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad Slack signature: %d", response.StatusCode)
	}
}

// withAddress is a snapshot at an address, with its own card and device.
func withAddress(id, name, holder, line1 string) map[string]any {
	s := snapshot(id)
	s["full_name"] = name
	s["payment_methods"].([]map[string]any)[0]["holder_name"] = holder
	if line1 != "" {
		s["address"] = map[string]any{"line1": line1, "city": "Springfield", "postal_code": "62701", "country": "US"}
	}
	return s
}

func enrichment(env *testkit.Env, customer string) map[string]any {
	env.T.Helper()
	id := sentAlert(env, alertBody("enrich-"+customer, "kyc_mismatch", customer, "Check "+customer))["case_id"].(string)
	return env.Call(testkit.OpsAdmin, http.MethodGet, "/cases/"+id, nil).JSON(env.T)["alert"].(map[string]any)["enrichment"].(map[string]any)
}

// The facts are exact where they can be computed, and "not available" where they can't, never
// "no": a missing address is not a unique address.
func TestEnrichmentSaysNotAvailableNeverNo(t *testing.T) {
	env := testkit.New(t)
	for i, line := range []string{"12 High St., Apt 4", "12 high st apt 4", "12 HIGH ST APT 4"} {
		id := fmt.Sprintf("home-%d", i)
		if r := ingest(env, id, withAddress(id, "Ada Lovelace", "Ada Lovelace", line)); r.Status != http.StatusOK {
			t.Fatalf("ingest %s: %d %s", id, r.Status, r.Body)
		}
	}
	ingest(env, "alone", withAddress("alone", "Grace Hopper", "Grace Hopper", "1 Elsewhere Rd"))
	ingest(env, "no-address", withAddress("no-address", "Alan Turing", "A. M. Turing Ltd", ""))

	shared := enrichment(env, "home-0")
	address := shared["shared_address"].(map[string]any)
	if address["state"] != "computed" || address["accounts"] != float64(3) {
		t.Fatalf("shared address %v", address)
	}
	if m := shared["multiple_accounts"].(map[string]any); m["answer"] != "yes" || !slices.Contains(toStrings(m["via"]), "address") {
		t.Fatalf("multiple %v", m)
	}
	if n := shared["name_on_payment"].(map[string]any); n["answer"] != "match" {
		t.Fatalf("names %v", n)
	}

	alone := enrichment(env, "alone")
	if m := alone["multiple_accounts"].(map[string]any); m["answer"] != "no" {
		t.Fatalf("alone: every signal on file and none links, so no: %v", m)
	}

	missing := enrichment(env, "no-address")
	if a := missing["shared_address"].(map[string]any); a["state"] != alerts.NotAvailable || a["accounts"] != nil {
		t.Fatalf("no address: %v", a)
	}
	if m := missing["multiple_accounts"].(map[string]any); m["answer"] != alerts.NotAvailable || !slices.Contains(toStrings(m["missing"]), "address") {
		t.Fatalf("no address must not be 'no': %v", m)
	}
	if n := missing["name_on_payment"].(map[string]any); n["answer"] != "mismatch" {
		t.Fatalf("names %v", n)
	}

	unknown := enrichment(env, "nobody")
	for name, fact := range map[string]string{"shared_address": "state", "multiple_accounts": "answer", "name_on_payment": "answer"} {
		if v := unknown[name].(map[string]any)[fact]; v != alerts.NotAvailable {
			t.Fatalf("customer not on file, %s: %v", name, v)
		}
	}
}

// Severity is policy: ops publish it as a version, audited, and the queue re-sorts.
func TestSeverityIsAPublishedPolicyVersion(t *testing.T) {
	env := testkit.New(t)
	sentAlert(env, alertBody("v-1", "velocity", "c1", "velocity"))
	env.Clock.Advance(time.Minute)
	sentAlert(env, alertBody("g-1", "geolocation", "c2", "geolocation"))
	policies := env.Call(testkit.OpsAdmin, http.MethodGet, "/alert-policies", nil).JSON(t)
	current := policies["current"].(map[string]any)
	severities := current["severities"].(map[string]any)
	severities["velocity"] = "critical"
	change := map[string]any{"based_on_version": current["version"], "severities": severities, "sla_minutes": current["sla_minutes"],
		"note": "Velocity alerts precede most of our bonus abuse; triage them first."}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/alert-policies", change); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer published: %d", r.Status)
	}
	r := env.Call(testkit.OpsAdmin, http.MethodPost, "/alert-policies", change)
	if r.Status != http.StatusCreated || r.JSON(t)["version"] != float64(1) {
		t.Fatalf("publish: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/alert-policies", change); r.Status != http.StatusConflict {
		t.Fatalf("stale base version: %d", r.Status)
	}
	items := env.Call(testkit.Reviewer, http.MethodGet, "/alerts", nil).JSON(t)["items"].([]any)
	if first := items[0].(map[string]any); first["kind"] != "velocity" || first["severity"] != "critical" {
		t.Fatalf("queue not re-sorted: %v", first)
	}
	// Removing a kind, or an SLA outside 5 minutes to 7 days, is refused.
	delete(severities, "geolocation")
	change["based_on_version"] = float64(1)
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/alert-policies", change); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("kind removed: %d %s", r.Status, r.Body)
	}
}

func TestTheDatabaseGuardsAlerts(t *testing.T) {
	env := testkit.New(t)
	id := sentAlert(env, alertBody("g-1", "kyc_mismatch", "c1", "t"))["case_id"].(string)
	mustRefuse(t, env.TryExec(`UPDATE alert_events SET body = '{}' WHERE case_id = $1`, id), "append-only")
	mustRefuse(t, env.TryExec(`UPDATE alert_cases SET severity = 'low' WHERE id = $1`, id), "append-only")
	mustRefuse(t, env.TryExec(`DELETE FROM alert_keys WHERE case_id = $1`, id), "append-only")
	env.Exec(`UPDATE cases SET status = 'triaging', assignee_id = 'reviewer-1' WHERE id = $1`, id)
	mustRefuse(t, env.TryExec(`UPDATE cases SET status = 'dismissed' WHERE id = $1`, id), "without a person's resolution")
}
