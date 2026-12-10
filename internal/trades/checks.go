package trades

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/db"
)

// The checks for a trade review. Each is a pure function of Input: deterministic, with reasons
// and evidence, failing closed when it can't judge (a promo trade with no terms in force, or no
// bonus it belongs to).
const (
	CheckPromoTurnover = "promo_turnover"
	CheckTradeThrough  = "trade_through"
	CheckOpposing      = "opposing_linked_positions"
	CheckStakeSize     = "stake_size"
)

var CheckTitles = map[string]string{
	CheckPromoTurnover: "Promo turnover met",
	CheckTradeThrough:  "Trading through (both sides of a market)",
	CheckOpposing:      "Opposing positions across linked accounts",
	CheckStakeSize:     "Stake size against the customer's history",
}

// Reason codes, one per way a check fails. They key the procedures for trade reviews.
const (
	ReasonTurnoverNotMet    = "promo_turnover_not_met"
	ReasonTradeThrough      = "trade_through"
	ReasonOpposing          = "opposing_linked_positions"
	ReasonUnusualStake      = "unusual_stake"
	ReasonPromoTermsMissing = "promo_terms_missing"
	ReasonPromoGrantMissing = "promo_grant_missing"
)

// Reason is one failure, with the trades it's about.
type Reason struct {
	Code     string   `json:"code"`
	Message  string   `json:"message"`
	TradeIDs []string `json:"trade_ids"`
}

// Result is one check's outcome on one customer.
type Result struct {
	Check    string         `json:"check"`
	Title    string         `json:"title"`
	Outcome  string         `json:"outcome"` // pass or fail
	Reasons  []Reason       `json:"reasons"`
	Evidence map[string]any `json:"evidence"`
}

// Input is everything the checks look at, loaded once.
type Input struct {
	CustomerID   string
	Policy       Policy
	Now          time.Time
	Trades       []db.Trade                   // The customer's trades in the lookback window.
	PromoTrades  []db.Trade                   // The customer's promo-tagged trades, however old.
	Markets      map[string]db.Market         // Every market any trade above is on.
	Bonuses      []db.Bonus                   // The customer's bonuses granted under a promo.
	Terms        map[string][]db.PromoVersion // Each promo's versions, oldest first.
	Linked       map[string][]string          // Linked customer -> how (device, payment method, address).
	LinkedTrades []db.Trade                   // Linked customers' trades on this customer's markets.
}

// Checks is every check's result, in a fixed order, and the linked customers on the other side
// of an opposing position (their own reviews are opened with this one).
type Checks struct {
	Results  []Result `json:"results"`
	Involved []string `json:"-"`
}

func (c Checks) Failed() bool {
	return slices.ContainsFunc(c.Results, func(r Result) bool { return r.Outcome == "fail" })
}

// Run applies every check.
func Run(in Input) Checks {
	offsets, through := tradeThrough(in)
	opposing, involved := opposingPositions(in)
	return Checks{
		Results:  []Result{promoTurnover(in, offsets), through, opposing, stakeSize(in)},
		Involved: involved,
	}
}

func result(check string, reasons []Reason, evidence map[string]any) Result {
	outcome := "pass"
	if len(reasons) > 0 {
		outcome = "fail"
	}
	if reasons == nil {
		reasons = []Reason{}
	}
	return Result{Check: check, Title: CheckTitles[check], Outcome: outcome, Reasons: reasons, Evidence: evidence}
}

func (in Input) void(t db.Trade) bool { return in.Markets[t.MarketID].Status == "void" }

// termsAt is the promo version in force at a moment: the latest that took effect at or before it.
func (in Input) termsAt(promoID string, at time.Time) *db.PromoVersion {
	var found *db.PromoVersion
	for i, v := range in.Terms[promoID] {
		if !v.EffectiveFrom.After(at) {
			found = &in.Terms[promoID][i]
		}
	}
	return found
}

// tradeThrough is check 2: both sides of one market within the window, the smaller side at least
// the threshold share of the larger, cancels the risk. It returns the trades that were offset, so
// promo turnover never counts them.
func tradeThrough(in Input) (map[string]bool, Result) {
	window := time.Duration(in.Policy.TradeThroughWindowMinutes) * time.Minute
	byMarket := map[string][]db.Trade{}
	for _, t := range unique(in.Trades, in.PromoTrades) {
		if !in.void(t) {
			byMarket[t.MarketID] = append(byMarket[t.MarketID], t)
		}
	}
	offsets := map[string]bool{}
	var reasons []Reason
	var flagged []map[string]any
	for _, market := range sortedKeys(byMarket) {
		trades := byMarket[market]
		var buy, sell int64
		var ids []string
		for _, t := range trades {
			if !hasOpposite(t, trades, window) {
				continue
			}
			ids = append(ids, t.ID)
			if t.Side == "buy" {
				buy += t.StakeCents
			} else {
				sell += t.StakeCents
			}
		}
		smaller, larger := min(buy, sell), max(buy, sell)
		if smaller == 0 || smaller*100 < in.Policy.TradeThroughOffsetPercent*larger {
			continue
		}
		for _, id := range ids {
			offsets[id] = true
		}
		name := in.Markets[market].Name
		reasons = append(reasons, Reason{Code: ReasonTradeThrough, TradeIDs: ids, Message: fmt.Sprintf(
			"Both sides of %s within %s: %s bought against %s sold (%d%% offset).",
			name, words(window), usd(buy), usd(sell), smaller*100/larger)})
		flagged = append(flagged, map[string]any{"market_id": market, "market": name, "buy_cents": buy, "sell_cents": sell, "trade_ids": ids})
	}
	return offsets, result(CheckTradeThrough, reasons, map[string]any{
		"window_minutes": in.Policy.TradeThroughWindowMinutes, "offset_percent": in.Policy.TradeThroughOffsetPercent,
		"markets": orEmpty(flagged),
	})
}

func hasOpposite(t db.Trade, trades []db.Trade, window time.Duration) bool {
	for _, o := range trades {
		if o.Side != t.Side && absDuration(o.PlacedAt.Sub(t.PlacedAt)) <= window {
			return true
		}
	}
	return false
}

// promoTurnover is check 1: every bonus the operator has released (completed) had its turnover
// met, counting only trades eligible under the terms in force when each was placed: an eligible
// market type, at least the minimum price, not on a voided market, and not traded through.
func promoTurnover(in Input, offsets map[string]bool) Result {
	var reasons []Reason
	type counted struct {
		TradeID string `json:"trade_id"`
		PromoID string `json:"promo_id"`
		BonusID string `json:"bonus_id,omitempty"`
		Stake   int64  `json:"stake_cents"`
		Version int32  `json:"terms_version,omitempty"`
		Counted bool   `json:"counted"`
		Why     string `json:"why,omitempty"` // Why it doesn't count.
	}
	var tradesOut []counted
	turnover := map[string]int64{} // By bonus.
	var noTerms, noGrant []string
	for _, t := range in.PromoTrades {
		c := counted{TradeID: t.ID, PromoID: *t.PromoID, Stake: t.StakeCents}
		bonus := grantFor(in.Bonuses, *t.PromoID, t.PlacedAt)
		terms := in.termsAt(*t.PromoID, t.PlacedAt)
		market := in.Markets[t.MarketID]
		switch {
		case bonus == nil:
			c.Why, noGrant = "no bonus under this promo before the trade", append(noGrant, t.ID)
		case terms == nil:
			c.BonusID, c.Why, noTerms = bonus.ID, "no promo terms in force when placed", append(noTerms, t.ID)
		default:
			c.BonusID, c.Version = bonus.ID, terms.Version
			switch {
			case market.Status == "void":
				c.Why = "market voided"
			case !slices.Contains(terms.EligibleMarketTypes, market.MarketType):
				c.Why = "market type " + market.MarketType + " not eligible"
			case t.PriceBp < terms.MinPriceBp:
				c.Why = fmt.Sprintf("price %.2f under the minimum %.2f", Price(t.PriceBp), Price(terms.MinPriceBp))
			case offsets[t.ID]:
				c.Why = "traded through: offset by the other side"
			default:
				c.Counted = true
				turnover[bonus.ID] += t.StakeCents
			}
		}
		tradesOut = append(tradesOut, c)
	}
	if len(noGrant) > 0 {
		reasons = append(reasons, Reason{Code: ReasonPromoGrantMissing, TradeIDs: noGrant,
			Message: fmt.Sprintf("%d promo trade(s) with no bonus granted under that promo beforehand: can't judge their turnover.", len(noGrant))})
	}
	if len(noTerms) > 0 {
		reasons = append(reasons, Reason{Code: ReasonPromoTermsMissing, TradeIDs: noTerms,
			Message: fmt.Sprintf("%d promo trade(s) placed when no terms for that promo were in force: can't judge them.", len(noTerms))})
	}
	var bonuses []map[string]any
	for _, b := range in.Bonuses {
		terms := in.termsAt(*b.PromoID, b.GrantedAt)
		row := map[string]any{"bonus_id": b.ID, "promo_id": *b.PromoID, "status": b.Status, "amount_cents": b.AmountCents,
			"turnover_cents": turnover[b.ID], "granted_at": b.GrantedAt}
		if terms == nil {
			row["terms_version"] = nil
			if b.Status == "completed" {
				reasons = append(reasons, Reason{Code: ReasonPromoTermsMissing, TradeIDs: []string{},
					Message: fmt.Sprintf("Bonus %s was granted when promo %s had no terms in force: its turnover can't be judged.", b.ID, *b.PromoID)})
			}
			bonuses = append(bonuses, row)
			continue
		}
		required := b.AmountCents * int64(terms.TurnoverMultipleX100) / 100
		row["terms_version"], row["required_cents"], row["turnover_multiple"] = terms.Version, required, float64(terms.TurnoverMultipleX100)/100
		bonuses = append(bonuses, row)
		if b.Status == "completed" && turnover[b.ID] < required {
			var ids []string
			for _, c := range tradesOut {
				if c.BonusID == b.ID {
					ids = append(ids, c.TradeID)
				}
			}
			reasons = append(reasons, Reason{Code: ReasonTurnoverNotMet, TradeIDs: orEmptyStrings(ids), Message: fmt.Sprintf(
				"Bonus %s (%s) was released with %s of %s turnover met under promo %s v%d (%.2gx).",
				b.ID, usd(b.AmountCents), usd(turnover[b.ID]), usd(required), *b.PromoID, terms.Version, float64(terms.TurnoverMultipleX100)/100)})
		}
	}
	return result(CheckPromoTurnover, reasons, map[string]any{"bonuses": orEmpty(bonuses), "trades": orEmptyOf(tradesOut)})
}

// grantFor is the bonus a promo trade counts toward: the latest granted under that promo at or
// before the trade.
func grantFor(bonuses []db.Bonus, promoID string, at time.Time) *db.Bonus {
	var found *db.Bonus
	for i, b := range bonuses {
		if b.PromoID != nil && *b.PromoID == promoID && !b.GrantedAt.After(at) {
			found = &bonuses[i]
		}
	}
	return found
}

// opposingPositions is check 3: a linked customer on the other side of the same market within
// the window, each side at least the minimum stake. It returns the linked customers involved.
func opposingPositions(in Input) (Result, []string) {
	window := time.Duration(in.Policy.OpposingWindowMinutes) * time.Minute
	type pair struct {
		Market      string `json:"market"`
		TradeID     string `json:"trade_id"`
		Side        string `json:"side"`
		Stake       int64  `json:"stake_cents"`
		LinkedID    string `json:"linked_customer_id"`
		LinkedVia   string `json:"linked_via"`
		LinkedTrade string `json:"linked_trade_id"`
		LinkedStake int64  `json:"linked_stake_cents"`
	}
	var pairs []pair
	involved := []string{}
	byCustomer := map[string][]string{}
	for _, t := range in.Trades {
		if in.void(t) || t.StakeCents < in.Policy.OpposingMinStakeCents {
			continue
		}
		for _, o := range in.LinkedTrades {
			if o.MarketID != t.MarketID || o.Side == t.Side || o.StakeCents < in.Policy.OpposingMinStakeCents ||
				absDuration(o.PlacedAt.Sub(t.PlacedAt)) > window || in.void(o) {
				continue
			}
			via := in.Linked[o.CustomerID]
			pairs = append(pairs, pair{Market: in.Markets[t.MarketID].Name, TradeID: t.ID, Side: t.Side, Stake: t.StakeCents,
				LinkedID: o.CustomerID, LinkedVia: joinWords(via), LinkedTrade: o.ID, LinkedStake: o.StakeCents})
			if !slices.Contains(involved, o.CustomerID) {
				involved = append(involved, o.CustomerID)
			}
			byCustomer[o.CustomerID] = appendUnique(appendUnique(byCustomer[o.CustomerID], t.ID), o.ID)
		}
	}
	slices.Sort(involved)
	var reasons []Reason
	for _, other := range involved {
		reasons = append(reasons, Reason{Code: ReasonOpposing, TradeIDs: byCustomer[other], Message: fmt.Sprintf(
			"Opposite positions to %s (linked by %s) on the same markets within %s.", other, joinWords(in.Linked[other]), words(window))})
	}
	linked := sortedKeys(in.Linked)
	return result(CheckOpposing, reasons, map[string]any{
		"window_minutes": in.Policy.OpposingWindowMinutes, "min_stake_cents": in.Policy.OpposingMinStakeCents,
		"linked_customers": orEmptyStrings(linked), "pairs": orEmptyOf(pairs),
	}), involved
}

// stakeSize is check 4: each trade against the median of the customer's earlier trades (up to
// the last 200). With too little history, against the new-customer limit instead.
func stakeSize(in Input) Result {
	var reasons []Reason
	var earlier []int64
	var unusual []map[string]any
	for _, t := range in.Trades {
		if in.void(t) {
			continue
		}
		recent := earlier[max(0, len(earlier)-200):]
		var basis string
		var limit int64
		if int64(len(recent)) < in.Policy.StakeMinHistory {
			history := "no earlier trades"
			if len(recent) > 0 {
				history = "only " + plural(int64(len(recent)), "earlier trade")
			}
			limit, basis = in.Policy.NewCustomerStakeCents, fmt.Sprintf("the new-customer limit of %s (%s)", usd(in.Policy.NewCustomerStakeCents), history)
		} else {
			median := medianOf(recent)
			limit, basis = median*in.Policy.StakeMultiple, fmt.Sprintf("%dx the median %s of %d earlier trades", in.Policy.StakeMultiple, usd(median), len(recent))
		}
		if t.StakeCents > limit {
			reasons = append(reasons, Reason{Code: ReasonUnusualStake, TradeIDs: []string{t.ID},
				Message: fmt.Sprintf("Trade %s staked %s, above %s.", t.ID, usd(t.StakeCents), basis)})
			unusual = append(unusual, map[string]any{"trade_id": t.ID, "stake_cents": t.StakeCents, "limit_cents": limit})
		}
		earlier = append(earlier, t.StakeCents)
	}
	return result(CheckStakeSize, reasons, map[string]any{
		"multiple": in.Policy.StakeMultiple, "min_history": in.Policy.StakeMinHistory,
		"new_customer_limit_cents": in.Policy.NewCustomerStakeCents, "unusual": orEmpty(unusual),
	})
}

func medianOf(values []int64) int64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func unique(lists ...[]db.Trade) []db.Trade {
	seen := map[string]bool{}
	var out []db.Trade
	for _, list := range lists {
		for _, t := range list {
			if !seen[t.ID] {
				seen[t.ID] = true
				out = append(out, t)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PlacedAt.Before(out[j].PlacedAt) })
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func appendUnique(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func words(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return plural(int64(d/(24*time.Hour)), "day")
	case d%time.Hour == 0:
		return plural(int64(d/time.Hour), "hour")
	default:
		return plural(int64(d/time.Minute), "minute")
	}
}

func plural(n int64, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func joinWords(list []string) string {
	switch len(list) {
	case 0:
		return "nothing on file"
	case 1:
		return list[0]
	}
	out := list[0]
	for _, s := range list[1 : len(list)-1] {
		out += ", " + s
	}
	return out + " and " + list[len(list)-1]
}

func usd(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s$%d.%02d", sign, cents/100, cents%100)
}

func orEmpty(list []map[string]any) []map[string]any {
	if list == nil {
		return []map[string]any{}
	}
	return list
}

func orEmptyStrings(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func orEmptyOf[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func tsOf(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}
