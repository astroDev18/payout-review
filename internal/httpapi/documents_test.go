package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/documents"
	"payoutreview/internal/testkit"
)

// askFor opens a document request on a fresh customer's withdrawal case, as a reviewer.
func askFor(env *testkit.Env, customer string, propose bool, kinds ...string) string {
	env.T.Helper()
	c := env.CleanCustomer(customer)
	from := env.Withdraw(c, 5000)["id"].(string)
	r := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+from+"/document-requests", map[string]any{
		"documents": kinds, "reason_code": "restriction_review", "deadline_days": 7, "propose_unrestrict": propose,
		"reason": "Restricted after a chargeback; INTERNAL-ONLY suspicion of account sharing.",
	})
	if r.Status != http.StatusCreated {
		env.T.Fatalf("request documents: %d %s", r.Status, r.Body)
	}
	return r.JSON(env.T)["request_id"].(string)
}

func docPage(env *testkit.Env, user, id string) map[string]any {
	env.T.Helper()
	r := env.Call(user, http.MethodGet, "/document-requests/"+id, nil)
	if r.Status != http.StatusOK {
		env.T.Fatalf("document request: %d %s", r.Status, r.Body)
	}
	return r.JSON(env.T)
}

func request(page map[string]any) map[string]any { return page["request"].(map[string]any) }

func items(page map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, item := range page["items"].([]any) {
		i := item.(map[string]any)
		out[i["kind"].(string)] = i
	}
	return out
}

func vendorRequestID(env *testkit.Env, id string) *string {
	env.T.Helper()
	v := request(docPage(env, testkit.OpsAdmin, id))["vendor"].(map[string]any)["request_id"]
	if v == nil {
		env.T.Fatal("no vendor request yet")
	}
	s := v.(string)
	return &s
}

// upload plays the customer giving the vendor a document, and runs the worker.
func customerUploads(env *testkit.Env, id, customer, kind, result string) {
	env.T.Helper()
	if _, err := env.KYC.Upload(context.Background(), customer, vendorRequestID(env, id), kind, result, nil); err != nil {
		env.T.Fatal(err)
	}
	env.SyncDocuments()
}

func itemPath(env *testkit.Env, id, kind, action string) string {
	env.T.Helper()
	return fmt.Sprintf("/document-requests/%s/items/%v/%s", id, items(docPage(env, testkit.OpsAdmin, id))[kind]["id"], action)
}

func passAll(env *testkit.Env, user, id, kind string, checks ...string) {
	env.T.Helper()
	for _, check := range checks {
		if r := env.Call(user, http.MethodPost, itemPath(env, id, kind, "checks"), map[string]any{"check": check, "result": "pass"}); r.Status != http.StatusOK {
			env.T.Fatalf("check %s %s: %d %s", kind, check, r.Status, r.Body)
		}
	}
}

// received is a request whose documents have all arrived and are claimed by reviewer-1.
func received(env *testkit.Env, customer string, propose bool, results map[string]string) string {
	env.T.Helper()
	kinds := make([]string, 0, len(results))
	for _, k := range documents.Kinds {
		if results[k] != "" {
			kinds = append(kinds, k)
		}
	}
	id := askFor(env, customer, propose, kinds...)
	env.SyncDocuments()
	for _, kind := range kinds {
		customerUploads(env, id, customer, kind, results[kind])
	}
	if s := env.Status(id); s != "received" {
		env.T.Fatalf("status %s after every upload", s)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/claim", nil); r.Status != http.StatusOK {
		env.T.Fatalf("claim: %d %s", r.Status, r.Body)
	}
	return id
}

func TestADocumentRequestGoesToTheVendorThenToAReviewer(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "photo_id", "selfie")
	page := docPage(env, testkit.Reviewer, id)
	r := request(page)
	if env.Status(id) != "requested" || r["waiting_on"] != "vendor" || r["deadline"] != nil {
		t.Fatalf("before the vendor: %s %v", env.Status(id), r)
	}
	message := page["messages"].([]any)[0].(map[string]any)
	body := message["body"].(string)
	if message["state"] != "draft" || message["kind"] != "request" || !strings.Contains(body, "• Photo ID") || !strings.Contains(body, "7 days") {
		t.Fatalf("request message %v", message)
	}
	if strings.Contains(body, "INTERNAL-ONLY") {
		t.Fatal("the internal reason reached the customer's message")
	}
	if done := env.SyncDocuments(); done.Created != 1 {
		t.Fatalf("sync %+v", done)
	}
	r = request(docPage(env, testkit.Reviewer, id))
	deadline, _ := time.Parse(time.RFC3339, r["deadline"].(string))
	if r["waiting_on"] != "customer" || !deadline.Equal(env.Clock.Now().Add(7*24*time.Hour)) {
		t.Fatalf("after the vendor: %v", r)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/claim", nil); r.Status != http.StatusConflict {
		t.Fatalf("claimed before the documents arrived: %d", r.Status)
	}
	customerUploads(env, id, "c1", "photo_id", "passed")
	if env.Status(id) != "requested" || items(docPage(env, testkit.Reviewer, id))["photo_id"]["state"] != "received" {
		t.Fatalf("one of two: %s", env.Status(id))
	}
	customerUploads(env, id, "c1", "selfie", "passed")
	if env.Status(id) != "received" {
		t.Fatalf("both arrived: %s", env.Status(id))
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/document-requests/"+id+"/claim", nil); r.Status != http.StatusForbidden {
		t.Fatalf("ops claimed a review: %d", r.Status)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/claim", nil); r.Status != http.StatusOK || env.Status(id) != "under_review" {
		t.Fatalf("claim: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.Support, http.MethodGet, "/document-requests/"+id, nil); r.Status != http.StatusForbidden {
		t.Fatalf("support saw a document request: %d", r.Status)
	}
}

// Every check passed is the only way to accept a document; accepting all of them proposes lifting
// the restriction, which someone other than the reviewer must approve.
func TestAcceptingNeedsEveryCheckAndProposesAnUnrestrict(t *testing.T) {
	env := testkit.New(t)
	id := received(env, "c1", true, map[string]string{"photo_id": "passed", "bank_statement": "passed"})
	accept := map[string]any{"outcome": "accept"}
	r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "photo_id", "decision"), accept)
	if r.Status != http.StatusConflict || !slices.Contains(r.ErrorCodes(t), "checks_not_passed") {
		t.Fatalf("accepted unchecked: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.Reviewer2, http.MethodPost, itemPath(env, id, "photo_id", "checks"), map[string]any{"check": "name_matches", "result": "pass"}); r.Status != http.StatusConflict {
		t.Fatalf("someone else's review: %d", r.Status)
	}
	passAll(env, testkit.Reviewer, id, "photo_id", "name_matches", "not_expired")
	passAll(env, testkit.Reviewer, id, "bank_statement", "name_matches", "bank_account_matches")
	for _, kind := range []string{"photo_id", "bank_statement"} {
		if r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, kind, "decision"), accept); r.Status != http.StatusOK {
			t.Fatalf("accept %s: %d %s", kind, r.Status, r.Body)
		}
	}
	resolved := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/resolve", map[string]any{"note": "ID and statement match the account."})
	if resolved.Status != http.StatusOK {
		t.Fatalf("resolve: %d %s", resolved.Status, resolved.Body)
	}
	out := resolved.JSON(t)["resolved"].(map[string]any)
	proposal := out["proposal"].(map[string]any)
	if out["outcome"] != "accepted" || env.Status(id) != "accepted" || proposal["outcome"] != "proposed" {
		t.Fatalf("resolved %v", out)
	}
	action := env.Call(testkit.Reviewer, http.MethodGet, "/account-actions/"+proposal["action_id"].(string), nil).JSON(t)
	if action["action"] != "unrestrict" || action["status"] != "proposed" || action["may_approve"] != false {
		t.Fatalf("the reviewer who accepted may approve their own unrestrict: %v", action)
	}
	if docs := action["evidence"].(map[string]any)["documents"].([]any); len(docs) != 2 {
		t.Fatalf("evidence %v", docs)
	}
	if n := env.Scalar(`SELECT count(*) FROM write_backs`); n != int64(0) {
		t.Fatal("an unrestrict was written back without approval")
	}
}

// The customer uploads the wrong document: the reviewer rejects it with a reason, and a follow-up
// request for that document is opened with its message drafted.
func TestAWrongDocumentIsRejectedAndAFollowUpIsDrafted(t *testing.T) {
	env := testkit.New(t)
	id := received(env, "c1", true, map[string]string{"photo_id": "passed", "proof_of_address": "wrong_document"})
	passAll(env, testkit.Reviewer, id, "photo_id", "name_matches", "not_expired")
	env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "photo_id", "decision"), map[string]any{"outcome": "accept"})
	if r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "proof_of_address", "decision"), map[string]any{"outcome": "reject"}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("rejected without a reason: %d", r.Status)
	}
	reason := "This is a gym membership card, not a utility bill or bank letter."
	if r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "proof_of_address", "decision"), map[string]any{"outcome": "reject", "reason": reason}); r.Status != http.StatusOK {
		t.Fatalf("reject: %d %s", r.Status, r.Body)
	}
	out := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/resolve", map[string]any{"note": "ID fine; wrong document for address."}).JSON(t)["resolved"].(map[string]any)
	if out["outcome"] != "rejected" || out["proposal"] != nil || env.Status(id) != "rejected" {
		t.Fatalf("resolved %v", out)
	}
	followUp := out["follow_up_id"].(string)
	page := docPage(env, testkit.Reviewer, followUp)
	if r := request(page); env.Status(followUp) != "requested" || r["follow_up_of"] != id || !slices.Equal(toStrings(r["documents"]), []string{"proof_of_address"}) {
		t.Fatalf("follow-up %v", r)
	}
	message := page["messages"].([]any)[0].(map[string]any)
	if message["kind"] != "follow_up" || !strings.Contains(message["body"].(string), reason) || message["state"] != "draft" {
		t.Fatalf("follow-up message %v", message)
	}
}

// The vendor passed it, the reviewer finds a mismatch: the reviewer's call stands, and the
// disagreement is on record.
func TestTheReviewersCallWinsOverTheVendor(t *testing.T) {
	env := testkit.New(t)
	id := received(env, "c1", false, map[string]string{"photo_id": "passed"})
	r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "photo_id", "checks"), map[string]any{"check": "name_matches", "result": "fail"})
	if r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("a fail without a note: %d", r.Status)
	}
	r = env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "photo_id", "checks"), map[string]any{
		"check": "name_matches", "result": "fail", "note": "The ID says Jon Smyth; the account is John Smith."})
	if r.Status != http.StatusOK {
		t.Fatalf("check: %d %s", r.Status, r.Body)
	}
	line := items(r.JSON(t))["photo_id"]["checklist"].([]any)[0].(map[string]any)
	latest := line["latest"].(map[string]any)
	if line["vendor_said"] != "pass" || latest["result"] != "fail" || latest["disagrees"] != true || latest["checked_by"] != testkit.Reviewer {
		t.Fatalf("checklist line %v", line)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'vendor_disagreement'`, id); n != int64(1) {
		t.Fatalf("disagreement not audited: %v", n)
	}
	passAll(env, testkit.Reviewer, id, "photo_id", "not_expired")
	if r := env.Call(testkit.Reviewer, http.MethodPost, itemPath(env, id, "photo_id", "decision"), map[string]any{"outcome": "accept"}); r.Status != http.StatusConflict {
		t.Fatalf("accepted over the reviewer's failed check: %d", r.Status)
	}
}

// While the vendor is down the request waits on it: no deadline runs, no reminder is drafted,
// nothing expires; when it's back, the time it was down is given back to the customer.
func TestWhileTheVendorIsDownTheRequestWaitsAndItsClockIsNoted(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "photo_id")
	env.KYC.SetDown(true)
	env.SyncDocuments()
	env.Clock.Advance(time.Hour)
	env.SyncDocuments()
	r := request(docPage(env, testkit.Reviewer, id))
	vendor := r["vendor"].(map[string]any)
	if r["waiting_on"] != "vendor" || vendor["state"] != "unreachable" || vendor["down_since"] == nil || r["deadline"] != nil {
		t.Fatalf("down before creation: %v", r)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'vendor_unreachable'`, id); n != int64(1) {
		t.Fatalf("an outage is one audit entry, got %v", n)
	}
	env.Clock.Advance(10 * 24 * time.Hour)
	if done := env.SyncDocuments(); done.Expired != 0 || done.Reminders != 0 || env.Status(id) != "requested" {
		t.Fatalf("expired or reminded while the vendor was down: %+v", done)
	}
	env.KYC.SetDown(false)
	env.Clock.Advance(documents.Backoff(99)) // The next retry, at the longest backoff.
	env.SyncDocuments()
	created := env.Clock.Now()
	r = request(docPage(env, testkit.Reviewer, id))
	deadline, _ := time.Parse(time.RFC3339, r["deadline"].(string))
	if r["waiting_on"] != "customer" || !deadline.Equal(created.Add(7*24*time.Hour)) {
		t.Fatalf("the deadline didn't start when the request reached the customer: %v", r)
	}

	// Down again after the request reached the customer: reminders pause and nothing expires;
	// once back, the deadline moves by the time the vendor was down.
	env.KYC.SetDown(true)
	env.Clock.Advance(time.Hour)
	env.SyncDocuments()
	env.Clock.Advance(3 * 24 * time.Hour) // A reminder was due after 2 days.
	if done := env.SyncDocuments(); done.Reminders != 0 {
		t.Fatalf("a reminder was drafted while the vendor was down: %+v", done)
	}
	env.Clock.Advance(5 * 24 * time.Hour) // Past the original deadline.
	if env.SyncDocuments(); env.Status(id) != "requested" {
		t.Fatalf("expired while the vendor was down: %s", env.Status(id))
	}
	env.KYC.SetDown(false)
	env.SyncDocuments()
	r = request(docPage(env, testkit.Reviewer, id))
	moved, _ := time.Parse(time.RFC3339, r["deadline"].(string))
	if want := deadline.Add(8*24*time.Hour + 0*time.Hour); !moved.Equal(want) {
		t.Fatalf("deadline %s, want %s (moved by the 8 days the vendor was down)", moved, want)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'vendor_reachable'`, id); n != int64(1) {
		t.Fatalf("the deadline move isn't audited: %v", n)
	}
}

// Reminders are drafted for a person to send; nothing reaches the customer on its own.
func TestRemindersAreDraftedAndNeverSentOnTheirOwn(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "photo_id", "selfie")
	env.SyncDocuments()
	customerUploads(env, id, "c1", "photo_id", "passed")
	env.Clock.Advance(49 * time.Hour)
	if done := env.SyncDocuments(); done.Reminders != 1 {
		t.Fatalf("sync %+v", done)
	}
	messages := docPage(env, testkit.Reviewer, id)["messages"].([]any)
	reminder := messages[len(messages)-1].(map[string]any)
	body := reminder["body"].(string)
	if reminder["kind"] != "reminder" || reminder["state"] != "draft" || reminder["drafted_by"] != "documents" ||
		!strings.Contains(body, "Selfie") || strings.Contains(body, "Photo ID") {
		t.Fatalf("reminder %v", reminder)
	}
	if n := env.Scalar(`SELECT count(*) FROM sim_helpdesk_tickets`); n != int64(0) {
		t.Fatalf("%v messages reached the customer without anyone pressing send", n)
	}
}

func TestAMessageIsSentOnlyWhenAPersonPressesSend(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "photo_id")
	message := docPage(env, testkit.Reviewer, id)["messages"].([]any)[0].(map[string]any)
	send := "/messages/" + message["id"].(string) + "/send"
	if r := env.Call(testkit.Support, http.MethodPost, send, map[string]any{}); r.Status != http.StatusForbidden {
		t.Fatalf("support sent a message: %d", r.Status)
	}
	env.Helpdesk.SetDown(true)
	if r := env.Call(testkit.Reviewer, http.MethodPost, send, map[string]any{}); r.Status != http.StatusBadGateway || r.JSON(t)["message"].(map[string]any)["state"] != "failed" {
		t.Fatalf("helpdesk down: %d %s", r.Status, r.Body)
	}
	env.Helpdesk.SetDown(false)
	edited := message["body"].(string) + "\n\nP.S. A photo of your driving licence is fine."
	r := env.Call(testkit.Reviewer, http.MethodPost, send, map[string]any{"body": edited})
	sent := r.JSON(t)["message"].(map[string]any)
	if r.Status != http.StatusOK || sent["state"] != "sent" || sent["sent_by"] != testkit.Reviewer || sent["final_body"] != edited || sent["body"] != message["body"] {
		t.Fatalf("send: %d %v", r.Status, sent)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, send, map[string]any{}); r.Status != http.StatusConflict || !slices.Contains(r.ErrorCodes(t), "already_sent") {
		t.Fatalf("sent twice: %d %s", r.Status, r.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM sim_helpdesk_tickets WHERE body = $1`, edited); n != int64(1) {
		t.Fatalf("tickets %v (a failed send then a send is one message)", n)
	}
}

// The helpdesk took the message but its answer was lost (a crash, a timeout): pressing send again
// reuses the message's key, so the customer gets it once.
func TestASendInterruptedAfterTheHelpdeskTookItIsNotSentTwice(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "photo_id")
	message := docPage(env, testkit.Reviewer, id)["messages"].([]any)[0].(map[string]any)
	key := env.Scalar(`SELECT idempotency_key::text FROM outbound_messages WHERE id = $1`, message["id"]).(string)
	env.Exec(`UPDATE outbound_messages SET state = 'sending', sent_by = 'reviewer-1', final_body = body WHERE id = $1`, message["id"])
	if _, err := env.Helpdesk.Send(context.Background(), documents.Outgoing{
		IdempotencyKey: uuid.MustParse(key), CustomerID: "c1", Subject: message["subject"].(string), Body: message["body"].(string),
	}); err != nil {
		t.Fatal(err)
	}
	r := env.Call(testkit.Reviewer, http.MethodPost, "/messages/"+message["id"].(string)+"/send", map[string]any{})
	if r.Status != http.StatusOK || r.JSON(t)["message"].(map[string]any)["state"] != "sent" {
		t.Fatalf("send after the lost answer: %d %s", r.Status, r.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM sim_helpdesk_tickets WHERE customer_id = 'c1'`); n != int64(1) {
		t.Fatalf("the customer got %v messages", n)
	}
}

// A request past its deadline expires and becomes the risk lead's task. It is never closed as
// fine, and nothing on it can be accepted any more.
func TestAnExpiredRequestRaisesATaskForTheRiskLead(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", true, "photo_id")
	env.SyncDocuments()
	env.Clock.Advance(7*24*time.Hour + time.Minute)
	if done := env.SyncDocuments(); done.Expired != 1 || env.Status(id) != "expired" {
		t.Fatalf("sync %+v, status %s", done, env.Status(id))
	}
	task := request(docPage(env, testkit.OpsAdmin, id))["overdue_case_id"].(string)
	page := env.Call(testkit.OpsAdmin, http.MethodGet, "/document-tasks/"+task, nil).JSON(t)
	if page["case"].(map[string]any)["status"] != "open" || !strings.Contains(page["why"].(string), "Photo ID") {
		t.Fatalf("task %v", page)
	}
	if r := env.Call(testkit.Reviewer, http.MethodGet, "/document-tasks/"+task, nil); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer opened the risk lead's task: %d", r.Status)
	}
	env.Call(testkit.OpsAdmin, http.MethodPost, "/document-tasks/"+task+"/claim", nil)
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/document-tasks/"+task+"/resolve", map[string]any{"outcome": "resolved", "note": "Called the customer; a new request is going out."}); r.Status != http.StatusOK {
		t.Fatalf("resolve task: %d %s", r.Status, r.Body)
	}
	if env.Status(id) != "expired" || env.Scalar(`SELECT count(*) FROM account_actions`) != int64(0) {
		t.Fatal("an expired request was closed as fine, or proposed an unrestrict")
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/document-requests/"+id+"/claim", nil); r.Status != http.StatusConflict {
		t.Fatalf("claimed an expired request: %d", r.Status)
	}
	if err := env.TryExec(`UPDATE cases SET status = 'requested' WHERE id = $1`, id); err == nil {
		t.Fatal("an expired request was moved back")
	}
}

// The customer emailed the document: staff uploaded it to the vendor, and a reviewer attaches the
// vendor's reference by hand, with a note.
func TestADocumentSentByEmailIsAttachedByHand(t *testing.T) {
	env := testkit.New(t)
	id := askFor(env, "c1", false, "bank_statement")
	env.SyncDocuments()
	ref, err := env.KYC.Upload(context.Background(), "c1", nil, "bank_statement", "passed", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := itemPath(env, id, "bank_statement", "attach")
	if r := env.Call(testkit.Reviewer, http.MethodPost, path, map[string]any{"document_ref": ref}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("attached without a note: %d", r.Status)
	}
	r := env.Call(testkit.Reviewer, http.MethodPost, path, map[string]any{"document_ref": ref, "note": "Emailed to support on 26 Nov; uploaded to the vendor by J. Doe."})
	if r.Status != http.StatusOK || env.Status(id) != "received" {
		t.Fatalf("attach: %d %s", r.Status, r.Body)
	}
	item := items(r.JSON(t))["bank_statement"]
	if item["received_via"] != "manual" || item["attached_by"] != testkit.Reviewer || item["document_ref"] != ref || item["checklist"].([]any)[0].(map[string]any)["vendor_said"] != nil {
		t.Fatalf("attached %v", item)
	}
}

// A viewing link is fetched from the vendor each time, never stored or cached, and expires.
func TestViewingLinksAreFetchedFreshAndExpire(t *testing.T) {
	env := testkit.New(t)
	id := received(env, "c1", false, map[string]string{"photo_id": "passed"})
	path := itemPath(env, id, "photo_id", "link")
	first := env.Call(testkit.Reviewer, http.MethodGet, path, nil)
	env.Clock.Advance(time.Second)
	second := env.Call(testkit.Reviewer, http.MethodGet, path, nil)
	if first.Status != http.StatusOK || first.Header.Get("Cache-Control") != "no-store" || first.JSON(t)["url"] == second.JSON(t)["url"] {
		t.Fatalf("links: %d %q %s", first.Status, first.Header.Get("Cache-Control"), first.Body)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodGet, path, nil); r.Status != http.StatusForbidden {
		t.Fatalf("ops opened a document: %d", r.Status)
	}
	if n := env.Scalar(`SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'document_viewed' AND actor_id = $2`, id, testkit.Reviewer); n != int64(2) {
		t.Fatalf("views audited %v", n)
	}
	link, _ := url.Parse(second.JSON(t)["url"].(string))
	view := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, link.String(), nil)
		req.SetPathValue("ref", strings.TrimPrefix(link.Path, "/demo/kyc/files/"))
		rec := httptest.NewRecorder()
		env.KYC.ServeFile(rec, req)
		return rec
	}
	if rec := view(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), documents.SpecimenMarker) {
		t.Fatalf("view: %d", rec.Code)
	}
	env.Clock.Advance(documents.LinkLifetime + time.Second)
	if rec := view(); rec.Code != http.StatusGone {
		t.Fatalf("an expired link still works: %d", rec.Code)
	}
}

// No document reaches our database or our logs: no column could hold one, and after a full run
// (uploads, checks, views) the specimen text appears in no table and no log line.
func TestNoDocumentEverReachesOurDatabaseOrLogs(t *testing.T) {
	var logs bytes.Buffer
	env := testkit.New(t)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	id := received(env, "c1", false, map[string]string{"photo_id": "passed", "selfie": "passed"})
	link := env.Call(testkit.Reviewer, http.MethodGet, itemPath(env, id, "photo_id", "link"), nil).JSON(t)["url"].(string)
	parsed, _ := url.Parse(link)
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.SetPathValue("ref", strings.TrimPrefix(parsed.Path, "/demo/kyc/files/"))
	rec := httptest.NewRecorder()
	env.KYC.ServeFile(rec, req)
	if !strings.Contains(rec.Body.String(), documents.SpecimenMarker) {
		t.Fatal("the specimen wasn't viewed, so this test would prove nothing")
	}

	columns := env.Scalar(`SELECT coalesce(string_agg(table_name || '.' || column_name, ', '), '') FROM information_schema.columns
		WHERE table_schema = 'public' AND (data_type = 'bytea'
		   OR column_name ~ '(content|file|image|payload|base64|blob|scan|photo)')
		  -- The name of a processor's settlement report (step 5), not a customer document.
		  AND (table_name, column_name) <> ('processor_reports', 'filename')
		  -- An API key's SHA-256, held to exactly 32 bytes by a check constraint.
		  AND (table_name, column_name) <> ('api_keys', 'secret_hash')`)
	if columns != "" {
		t.Fatalf("columns that could hold a document: %v", columns)
	}
	tables := env.Scalar(`SELECT string_agg(table_name, ',') FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`).(string)
	for _, table := range strings.Split(tables, ",") {
		if n := env.Scalar(fmt.Sprintf(`SELECT count(*) FROM %q t WHERE t::text LIKE '%%' || $1 || '%%'`, table), documents.SpecimenMarker); n != int64(0) {
			t.Fatalf("a document's content is in table %s", table)
		}
	}
	if logs.Len() == 0 {
		t.Fatal("no logs captured, so this test would prove nothing")
	}
	if strings.Contains(logs.String(), documents.SpecimenMarker) || strings.Contains(logs.String(), "sig=") {
		t.Fatal("a document or a viewing link reached the logs")
	}
}

// The wording is the operator's: versions published with a note, refused when stale, when they use
// a placeholder that doesn't exist, or when they drop the list of documents.
func TestMessageTemplatesArePublishedVersions(t *testing.T) {
	env := testkit.New(t)
	change := map[string]any{"template": "document_request", "based_on_version": 0, "subject": "Documents for your account",
		"body": "Dear {{customer_name}},\n\nPlease send:\n{{documents}}\n\nwithin {{deadline_days}} days.", "note": "Legal asked for 'Dear'."}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/message-templates", change); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer published wording: %d", r.Status)
	}
	bad := map[string]any{}
	for k, v := range change {
		bad[k] = v
	}
	bad["body"] = "Dear {{customer_name}}, your case {{reason}}: {{documents}}"
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/message-templates", bad); r.Status != http.StatusUnprocessableEntity || !slices.Contains(r.ErrorCodes(t), "unknown_placeholder") {
		t.Fatalf("the internal reason as a placeholder: %d %s", r.Status, r.Body)
	}
	bad["body"] = "Dear {{customer_name}}, please send us your documents."
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/message-templates", bad); !slices.Contains(r.ErrorCodes(t), "missing_list") {
		t.Fatalf("no list of documents: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/message-templates", change); r.Status != http.StatusCreated || r.JSON(t)["version"] != float64(1) {
		t.Fatalf("publish: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/message-templates", change); r.Status != http.StatusConflict {
		t.Fatalf("stale base: %d", r.Status)
	}
	id := askFor(env, "c1", false, "selfie")
	message := docPage(env, testkit.Reviewer, id)["messages"].([]any)[0].(map[string]any)
	if message["template_version"] != float64(1) || !strings.HasPrefix(message["body"].(string), "Dear Ada,") || !strings.Contains(message["body"].(string), "• Selfie") {
		t.Fatalf("drafted from %v: %q", message["template_version"], message["body"])
	}
}

func TestTheDatabaseGuardsDocuments(t *testing.T) {
	env := testkit.New(t)
	id := received(env, "c1", false, map[string]string{"photo_id": "passed"})
	item := items(docPage(env, testkit.Reviewer, id))["photo_id"]["id"]
	mustRefuse(t, env.TryExec(`UPDATE document_items SET state = 'accepted', decided_by = 'reviewer-1', decided_at = now() WHERE id = $1`, item), "without every check passed")
	mustRefuse(t, env.TryExec(`UPDATE document_items SET state = 'accepted', decided_by = 'documents', decided_at = now() WHERE id = $1`, item), "without a person's decision")
	mustRefuse(t, env.TryExec(`INSERT INTO document_checks (item_id, kind, check_name, result, checked_by, checked_at) VALUES ($1, 'photo_id', 'name_matches', 'pass', 'documents', now())`, item), "not by a person")
	passAll(env, testkit.Reviewer, id, "photo_id", "name_matches")
	mustRefuse(t, env.TryExec(`UPDATE document_checks SET result = 'fail'`), "append-only")
	env.Exec(`INSERT INTO case_resolutions (case_id, outcome, note, resolved_by, resolved_at, opening) VALUES ($1, 'accepted', 'x', 'reviewer-1', now(), 1)`, id)
	mustRefuse(t, env.TryExec(`UPDATE cases SET status = 'accepted' WHERE id = $1`, id), "with a document not accepted")
	message := docPage(env, testkit.Reviewer, id)["messages"].([]any)[0].(map[string]any)["id"]
	mustRefuse(t, env.TryExec(`UPDATE outbound_messages SET state = 'sent', sent_by = 'documents', final_body = body, sent_at = now(), helpdesk_ticket_id = 'x' WHERE id = $1`, message), "without a person pressing send")
	mustRefuse(t, env.TryExec(`UPDATE outbound_messages SET body = 'changed' WHERE id = $1`, message), "draft cannot change")
}
