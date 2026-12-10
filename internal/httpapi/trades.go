package httpapi

import (
	"net/http"
	"strings"

	"payoutreview/internal/auth"
	"payoutreview/internal/cases"
	"payoutreview/internal/db"
	"payoutreview/internal/ingest"
	"payoutreview/internal/processor"
	"payoutreview/internal/trades"
)

func (s *Server) tradesEnv(r *http.Request, q *db.Queries, caller auth.Caller) trades.Env {
	return trades.Env{Q: q, Now: s.now(), Actor: actor(r, caller), Role: caller.Role,
		Policy: s.activePolicy(q), Narrator: s.narrator, Channel: s.tradeChannel}
}

// storeTrades writes a batch in the caller's transaction.
func (s *Server) storeTrades(r *http.Request, q *db.Queries, batch []trades.Trade, field string) (trades.Received, error) {
	if len(batch) == 0 {
		return trades.Received{Customers: []string{}}, nil
	}
	return trades.Store(r.Context(), q, batch, field, s.now())
}

// checkTrades runs the trade checks on customers with new trades, as the trades system actor, in
// the caller's transaction. Nil when there was nobody to check.
func (s *Server) checkTrades(r *http.Request, q *db.Queries, customers []string, trigger string) (*trades.Checked, error) {
	if len(customers) == 0 {
		return nil, nil
	}
	e := trades.Env{Q: q, Now: s.now(), Actor: trades.Worker, Policy: s.activePolicy(q), Narrator: s.narrator, Channel: s.tradeChannel}
	e.Actor.TraceID = traceIDFrom(r.Context())
	checked, err := e.Check(r.Context(), customers, trigger)
	return &checked, err
}

func hasPromoBonus(snapshot ingest.Snapshot) bool {
	for _, b := range snapshot.Bonuses {
		if b.PromoID != nil {
			return true
		}
	}
	return false
}

// tradeBatch is POST /ingest/trades: up to trades.MaxBatch trades, any customers.
type tradeBatch struct {
	Trades []trades.Trade `json:"trades"`
}

// tradesReceived is what a batch did: stored, and checked.
type tradesReceived struct {
	trades.Received
	TradeReviews *trades.Checked `json:"trade_reviews"`
}

func (s *Server) ingestTrades(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body tradeBatch
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		received, err := s.storeTrades(r, q, body.Trades, "trades")
		if err != nil {
			return nil, err
		}
		out := tradesReceived{Received: received}
		out.TradeReviews, err = s.checkTrades(r, q, received.Customers, "trades")
		return out, err
	})
}

// marketReceived is what sending a market did, and the re-checks a void ran.
type marketReceived struct {
	trades.MarketResult
	TradeReviews *trades.Checked `json:"trade_reviews"`
}

func (s *Server) ingestMarket(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	var body trades.Market
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		result, customers, err := trades.PutMarket(r.Context(), q, id, body, s.now())
		if err != nil {
			return nil, err
		}
		out := marketReceived{MarketResult: result}
		out.TradeReviews, err = s.checkTrades(r, q, customers, "market_void:"+id)
		return out, err
	})
}

func (s *Server) ingestPromo(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body trades.Promo
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		return trades.PutPromo(r.Context(), q, caller.UserID, strings.TrimSpace(r.PathValue("id")), body, s.now())
	})
}

// tradeReviewQueue is the list page, with the count of escalations past their SLA.
type tradeReviewQueue struct {
	Items   []trades.Summary `json:"items"`
	Overdue int64            `json:"overdue"`
}

func (s *Server) listTradeReviews(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	state := r.URL.Query().Get("state")
	if state == "" {
		state = "open"
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		items, err := trades.List(r.Context(), q, state, s.now())
		if err != nil {
			return nil, err
		}
		overdue, err := q.OverdueEscalations(r.Context(), s.now())
		return tradeReviewQueue{Items: items, Overdue: overdue}, err
	})
}

// tradeReviewPage is a review with its links and audit trail.
type tradeReviewPage struct {
	*trades.Detail
	Links []caseLink            `json:"links"`
	Audit []processor.CaseEvent `json:"audit"`
}

func (s *Server) tradeReviewPage(r *http.Request, q *db.Queries, caller auth.Caller) (*tradeReviewPage, error) {
	id, err := pathCaseID(r)
	if err != nil {
		return nil, err
	}
	detail, err := trades.Detailed(r.Context(), q, id, s.now())
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return nil, cases.NotYours()
	}
	page := &tradeReviewPage{Detail: detail, Audit: []processor.CaseEvent{}}
	if page.Links, err = s.links(r, q, id); err != nil {
		return nil, err
	}
	audit, err := q.ListCaseAudit(r.Context(), id)
	for _, event := range audit {
		page.Audit = append(page.Audit, processor.EventOf(event))
	}
	return page, err
}

func (s *Server) getTradeReview(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) { return s.tradeReviewPage(r, q, caller) })
}

func (s *Server) claimTradeReview(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if _, err := s.tradesEnv(r, q, caller).Claim(r.Context(), id); err != nil {
			return nil, err
		}
		return s.tradeReviewPage(r, q, caller)
	})
}

func (s *Server) escalateTradeReview(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body trades.Escalation
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		if _, err := s.tradesEnv(r, q, caller).Escalate(r.Context(), id, body); err != nil {
			return nil, err
		}
		return s.tradeReviewPage(r, q, caller)
	})
}

// tradeDecided is a decision and the review after it.
type tradeDecided struct {
	Decided trades.Decided   `json:"decided"`
	Page    *tradeReviewPage `json:"page"`
}

func (s *Server) decideTradeReview(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	id, err := pathCaseID(r)
	if err != nil {
		return err
	}
	var body trades.Decision
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		decided, err := s.tradesEnv(r, q, caller).Decide(r.Context(), id, body)
		if err != nil {
			return nil, err
		}
		page, err := s.tradeReviewPage(r, q, caller)
		return tradeDecided{Decided: decided, Page: page}, err
	})
}

// tradeRules is the trade rules page: the thresholds in force, every version, each threshold's
// bounds, and every promo's terms.
type tradeRules struct {
	Current trades.PolicyVersion   `json:"current"`
	History []trades.PolicyVersion `json:"history"`
	Fields  []trades.Field         `json:"fields"`
	Promos  []trades.Terms         `json:"promos"`
}

func (s *Server) getTradeRules(w http.ResponseWriter, r *http.Request, _ auth.Caller) error {
	return s.respond(w, r, func(q *db.Queries) (any, error) {
		history, err := trades.History(r.Context(), q)
		if err != nil {
			return nil, err
		}
		promos, err := trades.AllTerms(r.Context(), q)
		return tradeRules{Current: history[0], History: history, Fields: trades.Fields, Promos: promos}, err
	})
}

func (s *Server) publishTradeRules(w http.ResponseWriter, r *http.Request, caller auth.Caller) error {
	var body trades.PolicyChange
	if err := decodeJSON(r, &body); err != nil {
		return err
	}
	var out trades.PolicyVersion
	err := s.inTx(r, func(q *db.Queries) error {
		var err error
		out, err = trades.Publish(r.Context(), q, caller.UserID, caller.Role, s.now(), body)
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out)
	return nil
}
