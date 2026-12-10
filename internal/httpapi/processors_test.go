package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/investigation"
	"payoutreview/internal/lifecycle"
	"payoutreview/internal/processor"
	"payoutreview/internal/store"
	"payoutreview/internal/testkit"
)

// deposit is a processor item about one of a clean customer's deposits, matched by reference.
func deposit(c testkit.Customer, n int, status string) processor.Item {
	return processor.Item{
		EventID: "evt-" + uuid.NewString()[:8], Kind: processor.KindDeposit,
		ItemRef: fmt.Sprintf("%s-dispute-%d", c.ID, n), Reference: fmt.Sprintf("%s-deposit-%d", c.ID, n),
		Status: status, ReasonCode: "R10", OccurredAt: testkit.Now.Add(-time.Hour),
	}
}

func acks(t *testing.T, response testkit.Response) []map[string]any {
	t.Helper()
	if response.Status != http.StatusOK {
		t.Fatalf("processor event: %d %s", response.Status, response.Body)
	}
	var out []map[string]any
	for _, r := range response.JSON(t)["results"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func hasCode(codes []string, code string) bool { return slices.Contains(codes, code) }

// hardStop says whether the withdrawal's recommendation carries the code as a non-overridable
// reason: another hard reason (a charged-back deposit) must not hide that this one is soft.
func hardStop(env *testkit.Env, id string, code string) bool {
	env.T.Helper()
	recommendation := env.Investigation(id)["recommendation"].(map[string]any)
	for _, check := range recommendation["checks"].([]any) {
		for _, reason := range check.(map[string]any)["reasons"].([]any) {
			r := reason.(map[string]any)
			if r["code"] == code {
				return r["overridable"] == false
			}
		}
	}
	return false
}

func rows(env *testkit.Env, sql string, args ...any) int64 {
	env.T.Helper()
	return env.Scalar(sql, args...).(int64)
}

// genericReport is a generic-format report of items.
func genericReport(items ...processor.Item) []byte {
	a, _ := processor.Lookup(domain.ProcessorGeneric)
	var b strings.Builder
	b.WriteString(strings.Join(a.Info().ReportColumns, ",") + "\n")
	for _, i := range items {
		amount := ""
		if i.AmountCents > 0 {
			amount = fmt.Sprintf("%d.%02d", i.AmountCents/100, i.AmountCents%100)
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,%s,%s,%s,\n", i.ItemRef, i.Kind, i.TransactionID, i.Reference, i.Status,
			amount, i.ReasonCode, i.OccurredAt.Format(time.RFC3339))
	}
	return []byte(b.String())
}

func upload(env *testkit.Env, adapter string, report []byte, tracker []byte) testkit.Response {
	env.T.Helper()
	parts := []testkit.Part{{Name: "file", Body: report}}
	if tracker != nil {
		parts = append(parts, testkit.Part{Name: "tracker", Body: tracker})
	}
	return env.Upload(testkit.OpsAdmin, "/processors/"+adapter+"/reports", parts...)
}

func processorCase(env *testkit.Env, kind string) (string, string) {
	env.T.Helper()
	var id, status string
	err := env.Pool.QueryRow(context.Background(),
		`SELECT c.id::text, c.status FROM processor_cases p JOIN cases c ON c.id = p.id WHERE p.kind = $1 ORDER BY c.opened_at LIMIT 1`,
		kind).Scan(&id, &status)
	if err != nil {
		env.T.Fatalf("no %s case: %v", kind, err)
	}
	return id, status
}

// A chargeback matched to a deposit opens a case on that customer and deposit, and the
// customer's open withdrawal becomes a hard stop in the same transaction.
func TestAChargebackOpensACaseAndHardStopsOpenWithdrawals(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"].(string)
	if _, codes := env.Recommendation(id); hasCode(codes, "processor_case_open") {
		t.Fatal("hard stop before any chargeback")
	}

	results := acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	if results[0]["outcome"] != "applied" || results[0]["withdrawals_rechecked"] != float64(1) {
		t.Fatalf("ack %v", results[0])
	}
	caseID, status := processorCase(env, "chargeback")
	if status != "declined" {
		t.Fatalf("chargeback case %s", status)
	}
	if customer := env.Scalar(`SELECT customer_id FROM cases WHERE id = $1`, caseID); customer != "c1" {
		t.Fatalf("matched to %v", customer)
	}
	if d := env.Scalar(`SELECT deposit_id FROM processor_cases WHERE id = $1`, caseID); d != "c1-deposit-3" {
		t.Fatalf("deposit %v", d)
	}
	outcome, codes := env.Recommendation(id)
	if !hasCode(codes, "processor_case_open") || outcome == "approve" {
		t.Fatalf("withdrawal after chargeback: %s %v", outcome, codes)
	}
	if !hardStop(env, id, "processor_case_open") {
		t.Fatal("an open chargeback case is overridable")
	}
	if response := env.Claim(testkit.Reviewer, id); response.Status != http.StatusOK {
		t.Fatal(response.Body)
	}
	if response := env.Decide(testkit.Reviewer, id, "approve", "looks fine"); response.Status == http.StatusOK {
		t.Fatal("a reviewer approved past an open chargeback")
	}
}

// The same chargeback by webhook, its retry, and the daily report is one fact and one case,
// and its cascade ran once.
func TestTheSameChargebackByWebhookAndReportIsOneCase(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	env.Withdraw(c, 20000)
	item := deposit(c, 3, "charged_back")
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, item))
	retry := acks(t, env.ProcessorEvent(domain.ProcessorGeneric, item))
	if retry[0]["duplicate"] != true {
		t.Fatalf("retry %v", retry[0])
	}
	// The same event ID with different content is refused, not applied as a new fact.
	reused := item
	reused.Status = "chargeback_reversed"
	if response := env.ProcessorEvent(domain.ProcessorGeneric, reused); response.Status != http.StatusConflict {
		t.Fatalf("reused event ID: %d %s", response.Status, response.Body)
	}
	report := upload(env, domain.ProcessorGeneric, genericReport(item), nil)
	if report.Status != http.StatusOK {
		t.Fatal(report.Body)
	}
	if seen := report.JSON(t)["already_on_file"]; seen != float64(1) {
		t.Fatalf("report: %s", report.Body)
	}
	if n := rows(env, `SELECT count(*) FROM processor_cases WHERE kind = 'chargeback'`); n != 1 {
		t.Fatalf("%d chargeback cases", n)
	}
	if n := rows(env, `SELECT count(*) FROM processor_events`); n != 1 {
		t.Fatalf("%d facts", n)
	}
	if n := rows(env, `SELECT count(*) FROM processor_sightings`); n != 2 {
		t.Fatalf("%d sightings, want webhook + report", n)
	}
	if n := rows(env, `SELECT count(*) FROM cascades`); n != 1 {
		t.Fatalf("%d cascades, want 1", n)
	}
}

func TestResendingAReportIsIdempotent(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	body := genericReport(deposit(c, 2, "returned"), deposit(c, 3, "charged_back"))
	first := upload(env, domain.ProcessorGeneric, body, nil)
	second := upload(env, domain.ProcessorGeneric, body, nil)
	if first.Status != http.StatusOK || second.Status != http.StatusOK {
		t.Fatal(first.Body, second.Body)
	}
	if second.JSON(t)["duplicate"] != true || second.JSON(t)["report_id"] != first.JSON(t)["report_id"] {
		t.Fatalf("resend: %s", second.Body)
	}
	if n := rows(env, `SELECT count(*) FROM processor_cases`); n != 2 {
		t.Fatalf("%d cases after a resend, want 2", n)
	}
	if n := rows(env, `SELECT count(*) FROM processor_reports`); n != 1 {
		t.Fatalf("%d reports", n)
	}
}

// A row that matches nothing (a deposit made before the customer was ingested) is a case for a
// person, never dropped; same-amount deposits are listed as candidates, not picked.
func TestAnUnmatchedRowBecomesACaseForAPerson(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	item := processor.Item{Kind: processor.KindDeposit, ItemRef: "cb-x", Reference: "deposit-from-before-ingest",
		Status: "charged_back", AmountCents: 50000, OccurredAt: testkit.Now.Add(-time.Hour)}
	report := upload(env, domain.ProcessorGeneric, genericReport(item), nil)
	if report.Status != http.StatusOK {
		t.Fatal(report.Body)
	}
	if cases := report.JSON(t)["cases"].([]any); len(cases) != 1 || cases[0].(map[string]any)["kind"] != "unmatched" {
		t.Fatalf("report doesn't name the unmatched case: %s", report.Body)
	}
	id, status := processorCase(env, "unmatched")
	if status != "open" || env.Scalar(`SELECT customer_id FROM cases WHERE id = $1`, id) != nil {
		t.Fatalf("unmatched case %s", status)
	}
	// A person matches it to the right deposit; from there it's a chargeback like any other.
	if response := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+id+"/claim", nil); response.Status != http.StatusOK {
		t.Fatal(response.Body)
	}
	resolve := env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+id+"/resolve", map[string]any{
		"outcome": "matched", "deposit_id": "c1-deposit-1", "note": "Same card and amount; confirmed with the processor.",
	})
	if resolve.Status != http.StatusOK {
		t.Fatal(resolve.Body)
	}
	if _, status := processorCase(env, "chargeback"); status != "declined" {
		t.Fatalf("matched row opened no chargeback: %s", status)
	}
	if by := env.Scalar(`SELECT matched_by FROM processor_cases WHERE kind = 'chargeback'`); by != "person" {
		t.Fatalf("matched_by %v", by)
	}
}

// A partial chargeback records its amount and still stops payouts.
func TestAPartialChargebackIsStillAHardStop(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"].(string)
	item := deposit(c, 3, "charged_back")
	item.AmountCents = 1500
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, item))
	if amount := env.Scalar(`SELECT amount_cents FROM processor_cases WHERE kind = 'chargeback'`); amount != int64(1500) {
		t.Fatalf("amount %v", amount)
	}
	if _, codes := env.Recommendation(id); !hasCode(codes, "processor_case_open") || !hardStop(env, id, "processor_case_open") {
		t.Fatalf("partial chargeback: %v", codes)
	}
}

// The processor reversing a chargeback closes the case; the hard stop lifts only through the
// re-check that follows, never directly.
func TestAReversedChargebackLiftsTheStopThroughARecheck(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"].(string)
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	before := env.RecommendationID(id)
	results := acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "chargeback_reversed")))
	if results[0]["outcome"] != "applied" {
		t.Fatalf("reversal %v", results[0])
	}
	if _, status := processorCase(env, "chargeback"); status != "reversed_by_processor" {
		t.Fatalf("case %s", status)
	}
	if env.RecommendationID(id) == before {
		t.Fatal("no re-check after the reversal")
	}
	if _, codes := env.Recommendation(id); hasCode(codes, "processor_case_open") || hasCode(codes, "deposit_charged_back") {
		t.Fatalf("stop still on after reversal: %v", codes)
	}
}

// A person resolves a chargeback with a reason code and the amount recovered, and is recorded
// as who adjusted it; the withdrawal is re-checked.
func TestResolvingAChargebackRecordsWhoAndHowMuch(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Withdraw(c, 20000)["id"].(string)
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	caseID, _ := processorCase(env, "chargeback")
	resolve := func(who string, body map[string]any) testkit.Response {
		return env.Call(who, http.MethodPost, "/cases/"+caseID+"/resolve", body)
	}
	body := map[string]any{"outcome": "resolved", "reason_code": "won_representment", "amount_recovered_cents": 50000, "note": "Won on evidence."}
	if response := resolve(testkit.Reviewer, body); !slices.Contains(response.ErrorCodes(t), "not_yours_to_resolve") {
		t.Fatalf("unclaimed resolve: %d %s", response.Status, response.Body)
	}
	env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+caseID+"/claim", nil)
	if response := resolve(testkit.Reviewer, map[string]any{"outcome": "resolved", "note": "x", "amount_recovered_cents": 99999999}); !slices.Contains(response.ErrorCodes(t), "reason_code_required") ||
		!slices.Contains(response.ErrorCodes(t), "invalid_amount") {
		t.Fatalf("bad resolve: %s", response.Body)
	}
	if response := resolve(testkit.Reviewer, body); response.Status != http.StatusOK {
		t.Fatal(response.Body)
	}
	if by := env.Scalar(`SELECT resolved_by FROM case_resolutions WHERE case_id = $1`, caseID); by != testkit.Reviewer {
		t.Fatalf("resolved by %v", by)
	}
	if _, codes := env.Recommendation(id); hasCode(codes, "processor_case_open") {
		t.Fatalf("still stopped after resolution: %v", codes)
	}
}

// A chargeback arriving after the payout went out is an urgent case for the risk lead and a
// reconciliation finding on the withdrawal.
func TestAChargebackAfterThePayoutIsUrgent(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	id := env.Approved(c, 20000)
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	if urgent := env.Scalar(`SELECT urgent FROM processor_cases WHERE kind = 'charged_back_after_payout'`); urgent != true {
		t.Fatalf("urgent %v", urgent)
	}
	if n := rows(env, `SELECT count(*) FROM reconciliation_findings WHERE withdrawal_id = $1 AND kind = 'charged_back_after_payout'`, id); n != 1 {
		t.Fatalf("%d findings", n)
	}
}

// Out of order: settled, then a late "pending". The later state wins only if the move is
// allowed; otherwise it's recorded and refused.
func TestOutOfOrderEventsAreRecordedAndRefused(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "settled")))
	late := acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "pending")))
	if late[0]["outcome"] != "refused_out_of_order" {
		t.Fatalf("late pending: %v", late[0])
	}
	if n := rows(env, `SELECT count(*) FROM processor_events WHERE outcome = 'refused_out_of_order'`); n != 1 {
		t.Fatalf("%d refused facts on record", n)
	}
	allowed := acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	if allowed[0]["outcome"] != "applied" {
		t.Fatalf("settled then charged back: %v", allowed[0])
	}
}

// Signatures: each adapter's own scheme, a wrong key, and a stale timestamp are refused before
// anything is read; the provider secret is the default key.
func TestProcessorWebhooksNeedTheirOwnSignature(t *testing.T) {
	rotated := []byte("simulator-new-key-that-is-long-enough!!!")
	env := testkit.New(t, testkit.Options{ProcessorKeys: map[string][][]byte{
		domain.ProcessorSimulator: {rotated, testkit.ProviderSecret},
	}})
	c := env.CleanCustomer("c1")
	item := deposit(c, 3, "SETTLED")
	wrong := []byte("not-the-key-not-the-key-not-the-key!!!!!")
	if response := env.ProcessorEventSigned(domain.ProcessorSimulator, item, wrong, env.Clock.Now()); response.Status != http.StatusUnauthorized {
		t.Fatalf("wrong key: %d", response.Status)
	}
	if response := env.ProcessorEventSigned(domain.ProcessorSimulator, item, rotated, env.Clock.Now().Add(-time.Hour)); response.Status != http.StatusUnauthorized {
		t.Fatalf("stale: %d", response.Status)
	}
	if response := env.ProcessorEventSigned(domain.ProcessorSimulator, item, rotated, env.Clock.Now()); response.Status != http.StatusOK {
		t.Fatalf("new key: %d %s", response.Status, response.Body)
	}
	if n := rows(env, `SELECT count(*) FROM processor_events`); n != 1 {
		t.Fatalf("%d facts; refused webhooks must record nothing", n)
	}
	if response := env.Call("", http.MethodPost, "/processors/no_such_processor/events", map[string]any{}); response.Status != http.StatusNotFound {
		t.Fatalf("unknown adapter: %d", response.Status)
	}
}

// Payout callbacks through any adapter work as /provider/events does: deduplicated, and paid
// only when that processor confirms.
func TestPayoutsThroughAnAdapterArePaidOnlyWhenConfirmed(t *testing.T) {
	for _, name := range []string{domain.ProcessorSimulator, domain.ProcessorPayNearMeExample, domain.ProcessorAeropayExample} {
		t.Run(name, func(t *testing.T) {
			env := testkit.New(t)
			id := env.Approved(env.CleanCustomer("c1"), 20000)
			a, _ := processor.Lookup(name)
			word := func(m processor.Canonical) string {
				for w, meaning := range a.BuiltIn()[processor.KindPayout] {
					if meaning == m {
						return w
					}
				}
				return ""
			}
			payout := func(status string) processor.Item {
				return processor.Item{EventID: "evt-" + uuid.NewString()[:8], Kind: processor.KindPayout,
					ItemRef: "po-" + id[:8], TransactionID: "po-" + id[:8], Reference: id, Status: status,
					OccurredAt: testkit.Now.Add(-time.Minute)}
			}
			acks(t, env.ProcessorEvent(name, payout(word(processor.PayoutReceived))))
			if status := env.Status(id); status != "submitted" {
				t.Fatalf("after received: %s", status)
			}
			paid := payout(word(processor.PayoutPaid))
			acks(t, env.ProcessorEvent(name, paid))
			if retry := acks(t, env.ProcessorEvent(name, paid)); retry[0]["duplicate"] != true {
				t.Fatalf("retry %v", retry[0])
			}
			if status := env.Status(id); status != "paid" {
				t.Fatalf("after paid: %s", status)
			}
			if n := rows(env, `SELECT count(*) FROM audit_events WHERE case_id = $1 AND action = 'provider_confirmed_paid'`, id); n != 1 {
				t.Fatalf("%d paid events", n)
			}
			if adapter := env.Scalar(`SELECT adapter FROM provider_events ORDER BY id DESC LIMIT 1`); adapter != name {
				t.Fatalf("provider event adapter %v", adapter)
			}
		})
	}
}

// An unknown payout word is recorded and refused, never mapped to a guess: the payout stays
// where it was and the word gets its grouped case.
func TestAnUnknownPayoutWordIsRefusedNotGuessed(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	item := processor.Item{EventID: "evt-1", Kind: processor.KindPayout, ItemRef: "po-1", Reference: id,
		Status: "PAYOUT_MAYBE", OccurredAt: testkit.Now}
	results := acks(t, env.ProcessorEvent(domain.ProcessorSimulator, item))
	if results[0]["outcome"] != "refused_unknown_status" || results[0]["meaning"] != nil {
		t.Fatalf("ack %v", results[0])
	}
	if status := env.Status(id); status != "approved" {
		t.Fatalf("status %s", status)
	}
	if _, status := processorCase(env, "status_unknown"); status != "open" {
		t.Fatalf("grouped case %s", status)
	}
}

type failingSummarizer struct{}

func (failingSummarizer) Summarize(context.Context, processor.Evidence) (processor.Draft, error) {
	return processor.Draft{}, errors.New("model outage")
}

// Forty withdrawals blocked by one unknown word are one grouped case, not forty. A model outage
// changes nothing about the block. Publishing a mapping re-runs all forty, and only that re-run
// clears their hard stops.
func TestOneUnknownWordIsOneCaseAndPublishingRerunsEveryBlockedWithdrawal(t *testing.T) {
	env := testkit.New(t, testkit.Options{Summarizer: failingSummarizer{}})
	var ids []string
	for i := range 40 {
		c := env.CleanCustomer(fmt.Sprintf("c%02d", i))
		ids = append(ids, env.Withdraw(c, 20000)["id"].(string))
		acks(t, env.ProcessorEvent(domain.ProcessorSimulator, deposit(c, 3, "SETTLED_HOLD")))
	}
	if n := rows(env, `SELECT count(*) FROM processor_cases WHERE kind = 'status_unknown'`); n != 1 {
		t.Fatalf("%d grouped cases, want 1", n)
	}
	groupID, _ := processorCase(env, "status_unknown")
	if n := rows(env, `SELECT count(*) FROM case_links WHERE case_id = $1 AND reason = 'blocked_by_status'`, groupID); n != 40 {
		t.Fatalf("%d linked withdrawals, want 40", n)
	}
	for _, id := range ids {
		if _, codes := env.Recommendation(id); !hasCode(codes, "processor_status_unknown") {
			t.Fatalf("%s not blocked: %v", id, codes)
		}
	}

	detail := env.Call(testkit.OpsAdmin, http.MethodGet, "/cases/"+groupID, nil).JSON(t)
	evidence := detail["processor"].(map[string]any)["evidence"].(map[string]any)
	if evidence["deposits"] != float64(40) || evidence["customers"] != float64(40) ||
		evidence["amount_cents"] != float64(40*50000) || evidence["open_withdrawals_blocked"] != float64(40) {
		t.Fatalf("evidence %v", evidence)
	}
	summary := env.Call(testkit.OpsAdmin, http.MethodPost, "/cases/"+groupID+"/status-summary", nil)
	if summary.Status != http.StatusOK || summary.JSON(t)["draft"] != nil {
		t.Fatalf("summary during an outage: %d %s", summary.Status, summary.Body)
	}
	if _, codes := env.Recommendation(ids[0]); !hasCode(codes, "processor_status_unknown") {
		t.Fatal("a model outage changed the block")
	}

	publish := env.Call(testkit.OpsAdmin, http.MethodPost, "/processors/simulator/status-maps", map[string]any{
		"based_on_version": 0, "note": "The simulator confirmed SETTLED_HOLD is settled after a review hold.",
		"add": map[string]any{"deposit": map[string]any{"SETTLED_HOLD": "deposit_settled"}},
	})
	if publish.Status != http.StatusOK {
		t.Fatal(publish.Body)
	}
	result := publish.JSON(t)
	if result["facts_reapplied"] != float64(40) || result["withdrawals_rechecked"] != float64(40) {
		t.Fatalf("publish %v", result)
	}
	if _, status := processorCase(env, "status_unknown"); status != "resolved" {
		t.Fatalf("grouped case %s", status)
	}
	for _, id := range ids {
		if _, codes := env.Recommendation(id); hasCode(codes, "processor_status_unknown") {
			t.Fatalf("%s still blocked after publishing: %v", id, codes)
		}
	}
	if again := env.Call(testkit.OpsAdmin, http.MethodPost, "/processors/simulator/status-maps", map[string]any{
		"based_on_version": 0, "note": "again", "add": map[string]any{"deposit": map[string]any{"X": "deposit_settled"}},
	}); again.Status != http.StatusConflict {
		t.Fatalf("stale publish: %d", again.Status)
	}
	if reviewer := env.Call(testkit.Reviewer, http.MethodPost, "/processors/simulator/status-maps", map[string]any{}); reviewer.Status != http.StatusForbidden {
		t.Fatalf("reviewer publish: %d", reviewer.Status)
	}
}

func watch(env *testkit.Env) processor.Watched {
	env.T.Helper()
	var watched processor.Watched
	err := store.InTx(context.Background(), env.AppPool, func(q *db.Queries) error {
		e := processor.Env{Q: q, Now: env.Clock.Now(), Actor: lifecycle.Actor{ID: domain.ActorReconciler},
			Policy:   func(context.Context) (investigation.Policy, error) { return investigation.BuiltInPolicy(), nil },
			Narrator: investigation.TemplateNarrator{}}
		var err error
		watched, err = e.Watch(context.Background(), investigation.BuiltInPolicy())
		return err
	})
	if err != nil {
		env.T.Fatal(err)
	}
	return watched
}

// A payout with no final status past its window opens a missing-event case; the event arriving
// later closes it, and the record keeps both.
func TestAMissingEventOpensACaseThatTheLateEventCloses(t *testing.T) {
	env := testkit.New(t)
	id := env.Approved(env.CleanCustomer("c1"), 20000)
	env.Clock.Advance(48 * time.Hour)
	if w := watch(env); w.MissingEvents != 1 || w.Outages != 0 {
		t.Fatalf("watch %+v", w)
	}
	if w := watch(env); w.MissingEvents != 0 {
		t.Fatalf("second watch reopened: %+v", w)
	}
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, processor.Item{EventID: "e1", Kind: processor.KindPayout,
		ItemRef: "po-1", Reference: id, Status: "received", OccurredAt: env.Clock.Now()}))
	if _, status := processorCase(env, "missing_event"); status != "auto_resolved" {
		t.Fatalf("missing event case %s", status)
	}
	caseID, _ := processorCase(env, "missing_event")
	if n := rows(env, `SELECT count(*) FROM audit_events WHERE case_id = $1 AND action IN ('opened', 'auto_resolved')`, caseID); n != 2 {
		t.Fatalf("%d audit events, want opened + auto_resolved", n)
	}
}

// A processor going quiet on many payouts at once is one outage case, not one per payout.
func TestAnAdapterOutageIsOneCase(t *testing.T) {
	env := testkit.New(t)
	for i := range 6 {
		env.Approved(env.CleanCustomer(fmt.Sprintf("c%d", i)), 20000)
	}
	env.Clock.Advance(48 * time.Hour)
	w := watch(env)
	if w.Outages != 1 || w.MissingEvents != 0 || w.Linked != 6 {
		t.Fatalf("watch %+v", w)
	}
	if n := rows(env, `SELECT count(*) FROM processor_cases`); n != 1 {
		t.Fatalf("%d cases, want 1 outage", n)
	}
}

// A report that disagrees with the webhooks opens a discrepancy case; tracker rows the report
// doesn't have each become a tracker-only case.
func TestReportDiscrepanciesAndTrackerOnlyRowsBecomeCases(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	webhookOnly := deposit(c, 1, "returned")
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, webhookOnly))
	reportOnly := deposit(c, 2, "charged_back")
	tracker := []byte("reference,status\nc1-dispute-2,open\ntracked-elsewhere-9,open\n")
	response := upload(env, domain.ProcessorGeneric, genericReport(reportOnly), tracker)
	if response.Status != http.StatusOK {
		t.Fatal(response.Body)
	}
	summary := response.JSON(t)
	discrepancy := summary["discrepancy"].(map[string]any)
	if len(discrepancy["report_only"].([]any)) != 1 || len(discrepancy["webhook_only"].([]any)) != 1 {
		t.Fatalf("discrepancy %v", discrepancy)
	}
	if only := summary["tracker_only"].([]any); len(only) != 1 || only[0] != "tracked-elsewhere-9" {
		t.Fatalf("tracker only %v", only)
	}
	for _, kind := range []string{"discrepancy", "tracker_only"} {
		if n := rows(env, `SELECT count(*) FROM processor_cases WHERE kind = $1`, kind); n != 1 {
			t.Fatalf("%d %s cases", n, kind)
		}
	}
}

// An unreadable row is a case, never a silent skip.
func TestAnUnreadableReportRowBecomesACase(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	good := genericReport(deposit(c, 3, "settled"))
	bad := append(good, []byte("cb-9,deposit,,,charged_back,abc,R1,yesterday,\n")...)
	response := upload(env, domain.ProcessorGeneric, bad, nil)
	if response.Status != http.StatusOK {
		t.Fatal(response.Body)
	}
	if n := rows(env, `SELECT count(*) FROM processor_cases WHERE kind = 'unreadable_row'`); n != 1 {
		t.Fatalf("%d unreadable-row cases", n)
	}
}

// The database itself refuses to close a processor case without a person's resolution, and to
// edit what a processor said.
func TestTheDatabaseGuardsProcessorCasesAndFacts(t *testing.T) {
	env := testkit.New(t)
	c := env.CleanCustomer("c1")
	acks(t, env.ProcessorEvent(domain.ProcessorGeneric, deposit(c, 3, "charged_back")))
	caseID, _ := processorCase(env, "chargeback")
	env.Call(testkit.Reviewer, http.MethodPost, "/cases/"+caseID+"/claim", nil)
	// As the schema owner, so it's the trigger refusing and not a missing grant.
	if err := env.TryExec(`UPDATE cases SET status = 'resolved' WHERE id = $1`, caseID); err == nil ||
		!strings.Contains(err.Error(), "without a person's resolution") {
		t.Fatalf("a chargeback closed without a resolution: %v", err)
	}
	if err := env.TryExec(`UPDATE processor_events SET outcome = 'no_change'`); err == nil ||
		!strings.Contains(err.Error(), "append-only") {
		t.Fatalf("a processor fact was edited: %v", err)
	}
	if err := env.TryExecAsApp(`DELETE FROM case_resolutions`); err == nil {
		t.Fatal("resolutions can be deleted")
	}
}
