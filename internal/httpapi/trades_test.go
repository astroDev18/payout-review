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

// The trading world: markets, promo terms, bonuses and trades, sent as the platform sends them.

func market(env *testkit.Env, id, marketType string) {
	env.T.Helper()
	r := env.Call(testkit.Platform, http.MethodPut, "/ingest/markets/"+id, map[string]any{"name": "Market " + id, "market_type": marketType, "status": "open"})
	if r.Status != http.StatusOK {
		env.T.Fatalf("market: %d %s", r.Status, r.Body)
	}
}

// promo sends terms: turnover multiple, eligible market types, minimum price, in force from `from`.
func promo(env *testkit.Env, id, multiple, minPrice string, from time.Time, types ...string) testkit.Response {
	env.T.Helper()
	return env.Call(testkit.Platform, http.MethodPut, "/ingest/promos/"+id, map[string]any{
		"name": "Promo " + id, "turnover_multiple": jsonNumber(multiple), "min_price": jsonNumber(minPrice),
		"eligible_market_types": types, "effective_from": from,
	})
}

type jsonNumber string

func (n jsonNumber) MarshalJSON() ([]byte, error) { return []byte(n), nil }

// promoBonus grants a bonus under a promo, with a status (completed = released by the operator).
func promoBonus(env *testkit.Env, id, customer, promoID string, cents int64, status string, granted time.Time) {
	env.T.Helper()
	env.Exec(`INSERT INTO bonuses (id, customer_id, amount_cents, wagering_required_cents, wagered_cents, status, granted_at, promo_id)
		VALUES ($1, $2, $3, 0, 0, $4, $5, $6)`, id, customer, cents, status, granted, promoID)
}

type tr struct {
	id, customer, market, side string
	stake                      int64
	price                      string
	at                         time.Time
	promo                      string
}

func (t tr) body() map[string]any {
	b := map[string]any{"id": t.id, "customer_id": t.customer, "market_id": t.market, "side": t.side,
		"stake_cents": t.stake, "price": jsonNumber(t.price), "placed_at": t.at}
	if t.promo != "" {
		b["promo_id"] = t.promo
	}
	return b
}

func sendTrades(env *testkit.Env, trades ...tr) testkit.Response {
	env.T.Helper()
	list := make([]map[string]any, len(trades))
	for i, t := range trades {
		list[i] = t.body()
	}
	return env.Call(testkit.Platform, http.MethodPost, "/ingest/trades", map[string]any{"trades": list})
}

func mustSend(env *testkit.Env, trades ...tr) map[string]any {
	env.T.Helper()
	r := sendTrades(env, trades...)
	if r.Status != http.StatusOK {
		env.T.Fatalf("trades: %d %s", r.Status, r.Body)
	}
	return r.JSON(env.T)
}

func openReview(env *testkit.Env, customer string) string {
	env.T.Helper()
	id, _ := env.Scalar(`SELECT r.id::text FROM trade_reviews r JOIN cases c ON c.id = r.id WHERE r.customer_id = $1 AND c.status <> 'decided'`, customer).(string)
	if id == "" {
		env.T.Fatalf("no open trade review for %s", customer)
	}
	return id
}

func reviewPage(env *testkit.Env, user, id string) map[string]any {
	env.T.Helper()
	r := env.Call(user, http.MethodGet, "/trade-reviews/"+id, nil)
	if r.Status != http.StatusOK {
		env.T.Fatalf("trade review: %d %s", r.Status, r.Body)
	}
	return r.JSON(env.T)
}

func reviewReasons(page map[string]any) []string {
	return toStrings(page["review"].(map[string]any)["reasons"])
}

// churned sets up c1 with a released $100 bonus under a 5x promo and $200 of eligible turnover:
// the turnover check fails.
func churned(env *testkit.Env) testkit.Customer {
	env.T.Helper()
	c := env.CleanCustomer("c1")
	market(env, "m1", "match_odds")
	market(env, "m2", "correct_score")
	if r := promo(env, "welcome", "5", "1.5", testkit.Now.Add(-30*24*time.Hour), "match_odds"); r.Status != http.StatusOK {
		env.T.Fatalf("promo: %d %s", r.Status, r.Body)
	}
	promoBonus(env, "c1-bonus", "c1", "welcome", 100_00, "completed", testkit.Now.Add(-10*24*time.Hour))
	at := testkit.Now.Add(-5 * 24 * time.Hour)
	mustSend(env,
		tr{"t1", "c1", "m1", "buy", 200_00, "2.0", at, "welcome"},                    // Counts.
		tr{"t2", "c1", "m2", "buy", 300_00, "3.0", at.Add(time.Hour), "welcome"},     // Ineligible market type.
		tr{"t3", "c1", "m1", "buy", 200_00, "1.2", at.Add(2 * time.Hour), "welcome"}, // Under the minimum price.
	)
	return c
}

func TestTradesAreIngestedPerEventAndInTheSnapshot(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	market(env, "m1", "match_odds")
	at := testkit.Now.Add(-time.Hour)
	out := mustSend(env, tr{"t1", "c1", "m1", "buy", 10_00, "2.1", at, ""})
	if out["accepted"] != float64(1) || !slices.Equal(toStrings(out["customers"]), []string{"c1"}) || out["trade_reviews"] == nil {
		t.Fatalf("batch %v", out)
	}
	if again := mustSend(env, tr{"t1", "c1", "m1", "buy", 10_00, "2.1", at, ""}); again["duplicate"] != float64(1) || again["accepted"] != float64(0) {
		t.Fatalf("a resend stored again: %v", again)
	}
	r := sendTrades(env, tr{"t1", "c1", "m1", "sell", 10_00, "2.1", at, ""})
	if r.Status != http.StatusUnprocessableEntity || !slices.Contains(r.ErrorCodes(t), "trade_changed") {
		t.Fatalf("a changed trade: %d %s", r.Status, r.Body)
	}
	r = sendTrades(env, tr{"t2", "c1", "nowhere", "buy", 10_00, "2.1", at, ""}, tr{"t3", "c1", "m1", "buy", 10_00, "2.12345", at, ""})
	if codes := r.ErrorCodes(t); r.Status != http.StatusUnprocessableEntity || !slices.Contains(codes, "unknown_market") && !slices.Contains(codes, "invalid_price") {
		t.Fatalf("bad trades: %d %s", r.Status, r.Body)
	}
	if n := env.Scalar(`SELECT count(*) FROM trades`); n != int64(1) {
		t.Fatalf("a refused batch left %v trades", n)
	}
	big := make([]tr, 5001)
	for i := range big {
		big[i] = tr{fmt.Sprintf("b%d", i), "c1", "m1", "buy", 100, "2", at, ""}
	}
	if r := sendTrades(env, big...); !slices.Contains(r.ErrorCodes(t), "too_many_trades") {
		t.Fatalf("over the batch limit: %d", r.Status)
	}
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/ingest/trades", map[string]any{"trades": []any{}}); r.Status != http.StatusForbidden {
		t.Fatalf("a reviewer ingested trades: %d", r.Status)
	}

	// The snapshot's trades are the customer's; the same ingest path stores them.
	snapshot := map[string]any{"full_name": "Grace Hopper", "kyc_status": "verified", "account_status": "active", "balance_cents": 0,
		"created_at": testkit.Now.Add(-400 * 24 * time.Hour), "payment_methods": []any{}, "device_ids": []any{}, "deposits": []any{},
		"bets": []any{}, "bonuses": []any{}, "risk_alerts": []any{}, "payout_history": []any{}, "ledger_entries": []any{},
		"trades": []any{map[string]any{"id": "s1", "market_id": "m1", "side": "sell", "stake_cents": 5_00, "price": 3, "placed_at": at}}}
	r = env.Call(testkit.Platform, http.MethodPut, "/ingest/customers/c2", snapshot)
	if r.Status != http.StatusOK || r.JSON(t)["counts"].(map[string]any)["trades"] != float64(1) {
		t.Fatalf("snapshot: %d %s", r.Status, r.Body)
	}
	if v := env.Scalar(`SELECT customer_id FROM trades WHERE id = 's1'`); v != "c2" {
		t.Fatalf("snapshot trade stored for %v", v)
	}
}

// A promo released without its turnover opens a review with its evidence package, and holds the
// customer's withdrawals until it's decided.
func TestAPromoReleasedWithoutTurnoverOpensAReviewThatHoldsWithdrawals(t *testing.T) {
	env := testkit.New(t)
	c := churned(env)
	id := openReview(env, "c1")
	withdrawal := env.Withdraw(c, 5000)["id"].(string)
	page := reviewPage(env, testkit.Reviewer, id)
	if env.Status(id) != "opened" || !slices.Equal(reviewReasons(page), []string{"promo_turnover_not_met"}) {
		t.Fatalf("review %s %v", env.Status(id), reviewReasons(page))
	}
	turnover := page["latest"].(map[string]any)["results"].([]any)[0].(map[string]any)
	bonus := turnover["evidence"].(map[string]any)["bonuses"].([]any)[0].(map[string]any)
	if bonus["turnover_cents"] != float64(200_00) || bonus["required_cents"] != float64(500_00) {
		t.Fatalf("turnover evidence %v", bonus)
	}
	why := map[string]string{}
	for _, row := range turnover["evidence"].(map[string]any)["trades"].([]any) {
		r := row.(map[string]any)
		why[r["trade_id"].(string)], _ = r["why"].(string)
	}
	if why["t1"] != "" || !strings.Contains(why["t2"], "not eligible") || !strings.Contains(why["t3"], "under the minimum") {
		t.Fatalf("per-trade reasons %v", why)
	}
	if terms := page["terms"].([]any); len(terms) != 1 || len(page["trades"].([]any)) != 3 {
		t.Fatalf("evidence package: %d terms, %d trades", len(terms), len(page["trades"].([]any)))
	}
	if !slices.Contains(reasonCodes(env, withdrawal), "trade_review_open") {
		t.Fatalf("the withdrawal isn't held: %v", reasonCodes(env, withdrawal))
	}
	if r := env.Call(testkit.Support, http.MethodGet, "/trade-reviews/"+id, nil); r.Status != http.StatusForbidden {
		t.Fatalf("support saw a trade review: %d", r.Status)
	}
	// More trades join the open review as another run; they don't open a second case.
	mustSend(env, tr{"t4", "c1", "m1", "buy", 10_00, "2.0", testkit.Now.Add(-time.Hour), "welcome"})
	if n := env.Scalar(`SELECT count(*) FROM trade_reviews`); n != int64(1) || len(reviewPage(env, testkit.Reviewer, id)["runs"].([]any)) != 2 {
		t.Fatalf("reviews %v", n)
	}
}

// Both sides of one market: a trade-through, and the offset stakes don't count as turnover.
func TestTradingThroughIsFlaggedAndNeverCountsAsTurnover(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	market(env, "m1", "match_odds")
	promo(env, "welcome", "1", "1.5", testkit.Now.Add(-30*24*time.Hour), "match_odds")
	promoBonus(env, "c1-bonus", "c1", "welcome", 100_00, "completed", testkit.Now.Add(-10*24*time.Hour))
	at := testkit.Now.Add(-2 * 24 * time.Hour)
	mustSend(env,
		tr{"b1", "c1", "m1", "buy", 100_00, "2.0", at, "welcome"},
		tr{"s1", "c1", "m1", "sell", 90_00, "2.02", at.Add(10 * time.Minute), "welcome"},
	)
	page := reviewPage(env, testkit.Reviewer, openReview(env, "c1"))
	reasons := reviewReasons(page)
	if !slices.Contains(reasons, "trade_through") || !slices.Contains(reasons, "promo_turnover_not_met") {
		t.Fatalf("reasons %v (190 of stake, all offset, so 0 of 100 turnover)", reasons)
	}
}

// The same pattern across 5 linked accounts: one review per customer, linked to each other, with
// one shared evidence view.
func TestOpposingPositionsAcrossFiveLinkedAccounts(t *testing.T) {
	env := testkit.New(t)
	market(env, "m1", "match_odds")
	ring := []string{"r1", "r2", "r3", "r4", "r5"}
	for _, id := range ring {
		env.CleanCustomer(id)
		env.Exec(`INSERT INTO customer_devices (customer_id, device_id) VALUES ($1, 'shared-phone')`, id)
	}
	// r1 already has an open review (an unusual stake elsewhere): the ring's reviews join its group.
	market(env, "m0", "match_odds")
	mustSend(env, tr{"r1-big", "r1", "m0", "buy", 2_000_00, "2.0", testkit.Now.Add(-5 * time.Hour), ""})
	firstGroup := env.Scalar(`SELECT group_id::text FROM trade_reviews WHERE customer_id = 'r1'`)
	at := testkit.Now.Add(-3 * time.Hour)
	var batch []tr
	for i, id := range ring {
		side := "buy"
		if i%2 == 1 {
			side = "sell"
		}
		batch = append(batch, tr{"ring-" + id, id, "m1", side, 200_00, "2.0", at.Add(time.Duration(i) * time.Minute), ""})
	}
	out := mustSend(env, batch...)
	if opened := out["trade_reviews"].(map[string]any)["opened"].([]any); len(opened) != 4 {
		t.Fatalf("opened %d reviews, want one per customer without one (4; r1's joined)", len(opened))
	}
	if n := env.Scalar(`SELECT count(DISTINCT group_id) FROM trade_reviews`); n != int64(1) || env.Scalar(`SELECT min(group_id::text) FROM trade_reviews`) != firstGroup {
		t.Fatalf("%v groups, want the one r1's review was already in", n)
	}
	page := reviewPage(env, testkit.Reviewer, openReview(env, "r1"))
	if len(page["group"].([]any)) != 5 || len(page["links"].([]any)) != 4 || len(page["shared_pairs"].([]any)) == 0 {
		t.Fatalf("group %d, links %d, shared pairs %d", len(page["group"].([]any)), len(page["links"].([]any)), len(page["shared_pairs"].([]any)))
	}
	if !slices.Contains(reviewReasons(page), "opposing_linked_positions") {
		t.Fatalf("reasons %v", reviewReasons(page))
	}
}

func TestAStakeFarAboveTheCustomersHistoryIsFlagged(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	env.CleanCustomer("c2")
	market(env, "m1", "match_odds")
	start := testkit.Now.Add(-20 * 24 * time.Hour)
	var history []tr
	for i := range 10 {
		history = append(history, tr{fmt.Sprintf("h%d", i), "c1", "m1", "buy", 10_00, "2.0", start.Add(time.Duration(i) * time.Hour), ""})
	}
	mustSend(env, history...)
	if n := env.Scalar(`SELECT count(*) FROM trade_reviews`); n != int64(0) {
		t.Fatal("ordinary stakes opened a review")
	}
	mustSend(env, tr{"big", "c1", "m1", "buy", 60_00, "2.0", testkit.Now.Add(-time.Hour), ""}) // 6x the $10 median.
	if !slices.Contains(reviewReasons(reviewPage(env, testkit.Reviewer, openReview(env, "c1"))), "unusual_stake") {
		t.Fatal("6x the median not flagged")
	}
	mustSend(env, tr{"first", "c2", "m1", "buy", 2_000_00, "2.0", testkit.Now.Add(-time.Hour), ""}) // Above the new-customer limit.
	if !slices.Contains(reviewReasons(reviewPage(env, testkit.Reviewer, openReview(env, "c2"))), "unusual_stake") {
		t.Fatal("a new customer's large stake not flagged")
	}
}

// A market that voids after the trades: they stop counting as turnover, and the checks re-run.
func TestAVoidedMarketIsExcludedAndTheChecksRerun(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	market(env, "m1", "match_odds")
	promo(env, "welcome", "2", "1.5", testkit.Now.Add(-30*24*time.Hour), "match_odds")
	promoBonus(env, "c1-bonus", "c1", "welcome", 100_00, "completed", testkit.Now.Add(-10*24*time.Hour))
	mustSend(env, tr{"t1", "c1", "m1", "buy", 250_00, "2.0", testkit.Now.Add(-24 * time.Hour), "welcome"})
	if n := env.Scalar(`SELECT count(*) FROM trade_reviews`); n != int64(0) {
		t.Fatal("turnover was met, yet a review opened")
	}
	r := env.Call(testkit.Platform, http.MethodPut, "/ingest/markets/m1", map[string]any{"name": "Market m1", "market_type": "match_odds", "status": "void"})
	out := r.JSON(t)
	if r.Status != http.StatusOK || out["voided"] != true || out["rechecks"] != float64(1) {
		t.Fatalf("void: %d %s", r.Status, r.Body)
	}
	id := openReview(env, "c1")
	page := reviewPage(env, testkit.Reviewer, id)
	if run := page["latest"].(map[string]any); run["trigger"] != "market_void:m1" || !slices.Contains(reviewReasons(page), "promo_turnover_not_met") {
		t.Fatalf("after the void: %v %v", run["trigger"], reviewReasons(page))
	}
	if r := env.Call(testkit.Platform, http.MethodPut, "/ingest/markets/m1", map[string]any{"name": "Market m1", "market_type": "match_odds", "status": "open"}); r.Status != http.StatusConflict {
		t.Fatalf("a void market reopened: %d", r.Status)
	}
}

// Terms changed after the trade: the trade is judged under the terms in force when it was placed.
// New terms can't be backdated, and a promo trade with no terms in force fails closed.
func TestTradesAreJudgedUnderTheTermsInForceWhenPlaced(t *testing.T) {
	env := testkit.New(t)
	env.CleanCustomer("c1")
	market(env, "m1", "match_odds")
	v1 := testkit.Now.Add(-30 * 24 * time.Hour)
	promo(env, "welcome", "1", "1.5", v1, "match_odds")
	promoBonus(env, "c1-bonus", "c1", "welcome", 100_00, "completed", testkit.Now.Add(-10*24*time.Hour))
	placed := testkit.Now.Add(-5 * 24 * time.Hour)
	// Stricter terms from after the trade: a 2.0 minimum would exclude the 1.6 trade.
	if r := promo(env, "welcome", "1", "2.0", placed.Add(time.Hour), "match_odds"); r.Status != http.StatusOK || r.JSON(t)["version"] != float64(2) {
		t.Fatalf("v2: %d %s", r.Status, r.Body)
	}
	mustSend(env, tr{"t1", "c1", "m1", "buy", 150_00, "1.6", placed, "welcome"})
	if n := env.Scalar(`SELECT count(*) FROM trade_reviews`); n != int64(0) {
		t.Fatal("judged under the later, stricter terms")
	}
	if r := promo(env, "welcome", "3", "2.0", v1.Add(time.Hour), "match_odds"); r.Status != http.StatusConflict || !slices.Contains(r.ErrorCodes(t), "terms_backdated") {
		t.Fatalf("backdated terms: %d %s", r.Status, r.Body)
	}
	if r := promo(env, "welcome", "1", "2.0", placed.Add(time.Hour), "match_odds"); r.JSON(t)["created"] != false {
		t.Fatal("an unchanged resend made a new version")
	}
	env.CleanCustomer("c2")
	promoBonus(env, "c2-bonus", "c2", "welcome", 100_00, "active", v1.Add(-24*time.Hour))
	mustSend(env, tr{"early", "c2", "m1", "buy", 10_00, "2.5", v1.Add(-time.Hour), "welcome"})
	if !slices.Contains(reviewReasons(reviewPage(env, testkit.Reviewer, openReview(env, "c2"))), "promo_terms_missing") {
		t.Fatal("a trade with no terms in force wasn't flagged")
	}
}

// Escalation hands the review to a named ops owner with an SLA, and tells them in Slack.
func TestEscalationAssignsANamedOpsOwnerWithAnSLAAndNotifiesThem(t *testing.T) {
	env := testkit.New(t)
	churned(env)
	id := openReview(env, "c1")
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id+"/claim", nil); r.Status != http.StatusOK || env.Status(id) != "under_review" {
		t.Fatalf("claim: %d %s", r.Status, r.Body)
	}
	escalate := "/trade-reviews/" + id + "/escalate"
	if r := env.Call(testkit.Reviewer, http.MethodPost, escalate, map[string]any{"owner_id": testkit.Reviewer2, "note": "Promo abuse?"}); !slices.Contains(r.ErrorCodes(t), "not_an_ops_owner") {
		t.Fatalf("escalated to a reviewer: %d %s", r.Status, r.Body)
	}
	if r := env.Call(testkit.Reviewer2, http.MethodPost, escalate, map[string]any{"owner_id": testkit.OpsAdmin, "note": "x"}); r.Status != http.StatusConflict {
		t.Fatalf("escalated by someone else: %d", r.Status)
	}
	r := env.Call(testkit.Reviewer, http.MethodPost, escalate, map[string]any{"owner_id": testkit.OpsAdmin, "note": "Looks like bonus churn; owner to decide on voiding."})
	page := r.JSON(t)
	review := page["review"].(map[string]any)
	if r.Status != http.StatusOK || env.Status(id) != "escalated" || page["case"].(map[string]any)["assignee_id"] != testkit.OpsAdmin || review["sla_due_at"] == nil {
		t.Fatalf("escalate: %d %s", r.Status, r.Body)
	}
	due, _ := time.Parse(time.RFC3339, review["sla_due_at"].(string))
	if !due.Equal(env.Clock.Now().Add(4 * time.Hour)) {
		t.Fatalf("SLA due %s, want 4 hours on", due)
	}
	slack := &alerts.Simulator{}
	slack.SetDown(true)
	if done := env.DeliverTradeEscalations(slack); done.Failed != 1 {
		t.Fatalf("delivery while Slack is down: %+v", done)
	}
	slack.SetDown(false)
	if done := env.DeliverTradeEscalations(slack); done.Sent != 0 {
		t.Fatal("retried before its backoff")
	}
	env.Clock.Advance(time.Minute)
	if done := env.DeliverTradeEscalations(slack); done.Sent != 1 {
		t.Fatalf("delivery once Slack was back: %+v", done)
	}
	posts := slack.Posts()
	if len(posts) != 1 || posts[0].Channel != "risk-ops" || !strings.Contains(posts[0].Text, testkit.OpsAdmin) || !strings.Contains(posts[0].Text, "promo_turnover_not_met") {
		t.Fatalf("posts %v", posts)
	}
	// The reviewer handed it over: only the ops owner decides now.
	if r := env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id+"/decision", map[string]any{"outcome": "no_action", "note": "x"}); r.Status != http.StatusConflict {
		t.Fatalf("the reviewer decided an escalated review: %d", r.Status)
	}
	if r := env.Call(testkit.OpsAdmin, http.MethodPost, "/trade-reviews/"+id+"/decision", map[string]any{"outcome": "no_action", "note": "Customer explained; legitimate hedging."}); r.Status != http.StatusOK || env.Status(id) != "decided" {
		t.Fatalf("the owner's decision: %d %s", r.Status, r.Body)
	}
}

// An owner who never answers: past the SLA the review is shown to the risk lead, and stays open.
func TestAnEscalationPastItsSLAIsShownAndNeverClosed(t *testing.T) {
	env := testkit.New(t)
	churned(env)
	id := openReview(env, "c1")
	env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id+"/claim", nil)
	env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id+"/escalate", map[string]any{"owner_id": testkit.OpsAdmin, "note": "Please look."})
	env.Clock.Advance(5 * time.Hour)
	queue := env.Call(testkit.OpsAdmin, http.MethodGet, "/trade-reviews?state=overdue", nil).JSON(t)
	items := queue["items"].([]any)
	if queue["overdue"] != float64(1) || len(items) != 1 || items[0].(map[string]any)["overdue"] != true {
		t.Fatalf("overdue queue %v", queue)
	}
	env.Clock.Advance(30 * 24 * time.Hour)
	mustSend(env, tr{"later", "c1", "m1", "buy", 10_00, "2.0", env.Clock.Now().Add(-time.Minute), ""})
	if env.Status(id) != "escalated" {
		t.Fatalf("an unanswered escalation became %s", env.Status(id))
	}
}

// "Void promo" and "restrict" only propose account actions; the hold lifts when it's decided.
func TestVoidPromoAndRestrictOnlyProposeAccountActions(t *testing.T) {
	env := testkit.New(t)
	c := churned(env)
	withdrawal := env.Withdraw(c, 5000)["id"].(string)
	id := openReview(env, "c1")
	env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id+"/claim", nil)
	decide := "/trade-reviews/" + id + "/decision"
	if r := env.Call(testkit.Reviewer, http.MethodPost, decide, map[string]any{"outcome": "void_promo", "note": "Churned the welcome bonus."}); !slices.Contains(r.ErrorCodes(t), "bonus_required") {
		t.Fatalf("void without a bonus: %d %s", r.Status, r.Body)
	}
	r := env.Call(testkit.Reviewer, http.MethodPost, decide, map[string]any{"outcome": "void_promo", "bonus_id": "c1-bonus", "note": "Churned the welcome bonus."})
	if r.Status != http.StatusOK || env.Status(id) != "decided" {
		t.Fatalf("decide: %d %s", r.Status, r.Body)
	}
	proposal := r.JSON(t)["decided"].(map[string]any)["proposal"].(map[string]any)
	actionID := proposal["action_id"].(string)
	a := action(env, testkit.OpsAdmin, actionID)
	if a["action"] != "void_promo" || a["bonus_id"] != "c1-bonus" || a["status"] != "proposed" {
		t.Fatalf("action %v", a)
	}
	if n := env.Scalar(`SELECT count(*) FROM write_backs`); n != int64(0) {
		t.Fatal("voided without an approval")
	}
	if slices.Contains(reasonCodes(env, withdrawal), "trade_review_open") {
		t.Fatal("still held after the review was decided")
	}
	if r := approve(env, testkit.OpsAdmin, actionID, ""); r.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	env.DeliverWriteBacks()
	if account := simAccount(env, "c1"); !slices.Contains(account.VoidedBonuses, "c1-bonus") {
		t.Fatalf("the admin didn't void it: %+v", account)
	}

	// A second customer: restrict is proposed, not applied.
	env.CleanCustomer("c2")
	mustSend(env, tr{"big", "c2", "m1", "buy", 5_000_00, "2.0", testkit.Now.Add(-time.Hour), ""})
	id2 := openReview(env, "c2")
	env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id2+"/claim", nil)
	r = env.Call(testkit.Reviewer, http.MethodPost, "/trade-reviews/"+id2+"/decision", map[string]any{"outcome": "restrict_proposed", "note": "Stake far out of pattern."})
	restrict := r.JSON(t)["decided"].(map[string]any)["proposal"].(map[string]any)
	if r.Status != http.StatusOK || action(env, testkit.OpsAdmin, restrict["action_id"].(string))["action"] != "restrict" || simAccount(env, "c2").Status != "active" {
		t.Fatalf("restrict: %d %s", r.Status, r.Body)
	}
}

func TestTheDatabaseGuardsTradeReviews(t *testing.T) {
	env := testkit.New(t)
	churned(env)
	id := openReview(env, "c1")
	mustRefuse(t, env.TryExec(`UPDATE trade_reviews SET escalated_to = 'reviewer-2', escalated_by = 'reviewer-1', escalated_at = now(),
		escalation_note = 'x', sla_due_at = now() WHERE id = $1`, id), "named ops owner")
	mustRefuse(t, env.TryExec(`UPDATE trade_reviews SET outcome = 'no_action', decided_by = 'trades', decided_at = now(), decision_note = 'x' WHERE id = $1`, id), "not by a person")
	env.Exec(`UPDATE cases SET status = 'under_review', assignee_id = 'reviewer-1' WHERE id = $1`, id)
	env.Exec(`INSERT INTO case_resolutions (case_id, outcome, note, resolved_by, resolved_at, opening) VALUES ($1, 'decided', 'x', 'reviewer-1', now(), 1)`, id)
	mustRefuse(t, env.TryExec(`UPDATE cases SET status = 'decided' WHERE id = $1`, id), "without an outcome")
	env.Exec(`UPDATE trade_reviews SET outcome = 'void_promo', decided_by = 'reviewer-1', decided_at = now(), decision_note = 'x' WHERE id = $1`, id)
	mustRefuse(t, env.TryExec(`UPDATE cases SET status = 'decided' WHERE id = $1`, id), "without the account action")
	mustRefuse(t, env.TryExec(`UPDATE trade_reviews SET outcome = 'no_action' WHERE id = $1`, id), "decision is final")
	mustRefuse(t, env.TryExec(`UPDATE trades SET stake_cents = 1`), "")
	mustRefuse(t, env.TryExec(`UPDATE trade_check_runs SET failed = false`), "")
	mustRefuse(t, env.TryExec(`INSERT INTO promo_versions (promo_id, version, name, turnover_multiple_x100, eligible_market_types, min_price_bp, effective_from, recorded_by, recorded_at)
		VALUES ('welcome', 2, 'x', 100, '{match_odds}', 10000, now() - interval '1 year', 'platform-wallet', now())`), "later moment")
	env.Exec(`UPDATE markets SET status = 'void', voided_at = now() WHERE id = 'm1'`)
	mustRefuse(t, env.TryExec(`UPDATE markets SET status = 'open', voided_at = NULL WHERE id = 'm1'`), "stays void")
}

// Every customer with new trades is checked, however many are in the batch: only the linked
// customers a run pulls in are capped.
func TestEveryCustomerWithNewTradesIsChecked(t *testing.T) {
	env := testkit.New(t)
	market(env, "m1", "match_odds")
	var batch []tr
	for i := range 60 {
		id := fmt.Sprintf("many-%02d", i)
		env.Exec(`INSERT INTO customers (id, full_name, kyc_status, account_status, balance_cents, created_at)
			VALUES ($1, 'Many', 'verified', 'active', 0, $2)`, id, testkit.Now.Add(-365*24*time.Hour))
		batch = append(batch, tr{"many-t" + id, id, "m1", "buy", 5_000_00, "2.0", testkit.Now.Add(-time.Hour), ""})
	}
	out := mustSend(env, batch...)
	checked := out["trade_reviews"].(map[string]any)
	if checked["customers_checked"] != float64(60) || len(checked["opened"].([]any)) != 60 {
		t.Fatalf("checked %v, opened %d of 60 large first stakes", checked["customers_checked"], len(checked["opened"].([]any)))
	}
}
