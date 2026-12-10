package trades

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// MaxBatch is the most trades one request carries; send more requests for more.
const MaxBatch = 5000

var idPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// Market is a market as the trading platform sends it.
type Market struct {
	Name       string `json:"name"`
	MarketType string `json:"market_type"` // What promo terms name as eligible, e.g. match_odds.
	Status     string `json:"status"`      // open, settled, void. Void is final.
}

// MarketResult is what sending a market did.
type MarketResult struct {
	MarketID string `json:"market_id"`
	Status   string `json:"status"`
	Voided   bool   `json:"voided"`   // This request voided it.
	Rechecks int    `json:"rechecks"` // Customers whose trade checks re-ran because of it.
}

// PutMarket records a market. Voiding it excludes its trades from every check from now on; the
// caller re-runs the checks for the customers it returns.
func PutMarket(ctx context.Context, q *db.Queries, id string, m Market, now time.Time) (MarketResult, []string, error) {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if !idPattern.MatchString(id) {
		add("id", "invalid_id", "Up to 64 letters, digits, dots, colons, dashes or underscores.")
	}
	m.Name, m.MarketType = strings.TrimSpace(m.Name), strings.TrimSpace(m.MarketType)
	if m.Name == "" || len(m.Name) > 200 {
		add("name", "name_required", "The market's name, up to 200 characters.")
	}
	if m.MarketType == "" || len(m.MarketType) > 64 {
		add("market_type", "market_type_required", "The market's type, as promo terms name it.")
	}
	if !slices.Contains([]string{"open", "settled", "void"}, m.Status) {
		add("status", "invalid_status", "open, settled or void.")
	}
	if len(problems) > 0 {
		return MarketResult{}, nil, domain.Invalid(problems...)
	}
	existing, err := store.Optional(q.GetMarketForUpdate(ctx, id))
	if err != nil {
		return MarketResult{}, nil, err
	}
	var voidedAt *time.Time
	if m.Status == "void" {
		voidedAt = &now
	}
	if existing == nil {
		err := q.InsertMarket(ctx, db.InsertMarketParams{ID: id, Name: m.Name, MarketType: m.MarketType, Status: m.Status, VoidedAt: tsOf(voidedAt), UpdatedAt: now})
		return MarketResult{MarketID: id, Status: m.Status}, nil, err
	}
	switch {
	case existing.Status == "void" && m.Status != "void":
		return MarketResult{}, nil, domain.Conflict(domain.Problem{Field: "status", Code: "market_void", Message: "This market is void, and stays void."})
	case existing.MarketType != m.MarketType:
		return MarketResult{}, nil, domain.Conflict(domain.Problem{Field: "market_type", Code: "market_type_fixed", Message: "A market's type can't change: past promo judgements depend on it."})
	case existing.Status == "void":
		return MarketResult{MarketID: id, Status: "void"}, nil, nil // Already void: nothing to redo.
	}
	err = q.UpdateMarket(ctx, db.UpdateMarketParams{ID: id, Name: m.Name, Status: m.Status, VoidedAt: tsOf(voidedAt), UpdatedAt: now})
	if err != nil || m.Status != "void" {
		return MarketResult{MarketID: id, Status: m.Status}, nil, err
	}
	customers, err := q.CustomersToRecheckAfterVoid(ctx, id)
	return MarketResult{MarketID: id, Status: "void", Voided: true, Rechecks: len(customers)}, customers, err
}

// Promo is a promo's terms as the operator sends them, in force from EffectiveFrom.
type Promo struct {
	Name                string      `json:"name"`
	TurnoverMultiple    json.Number `json:"turnover_multiple"` // Turnover needed, as a multiple of the bonus.
	EligibleMarketTypes []string    `json:"eligible_market_types"`
	MinPrice            json.Number `json:"min_price"` // Decimal price, e.g. 1.5.
	EffectiveFrom       time.Time   `json:"effective_from"`
}

// PromoResult is what sending terms did: a new version, or none when they were unchanged.
type PromoResult struct {
	PromoID string `json:"promo_id"`
	Version int32  `json:"version"`
	Created bool   `json:"created"`
}

// PutPromo records a promo's terms. Changed terms become a new version from their effective
// moment, which must be later than the current version's: trades already placed keep the terms
// they were placed under.
func PutPromo(ctx context.Context, q *db.Queries, actor, id string, p Promo, now time.Time) (PromoResult, error) {
	var problems []domain.Problem
	add := func(field, code, message string) {
		problems = append(problems, domain.Problem{Field: field, Code: code, Message: message})
	}
	if !idPattern.MatchString(id) {
		add("id", "invalid_id", "Up to 64 letters, digits, dots, colons, dashes or underscores.")
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || len(p.Name) > 200 {
		add("name", "name_required", "The promo's name, up to 200 characters.")
	}
	multiple, err := decimal(string(p.TurnoverMultiple), 2)
	if err != nil || multiple < 1 || multiple > 100000 {
		add("turnover_multiple", "invalid_multiple", "A multiple from 0.01 to 1000, with at most 2 decimals.")
	}
	minPrice, err := decimal(string(p.MinPrice), 4)
	if err != nil || minPrice < 10000 {
		add("min_price", "invalid_price", "A decimal price of at least 1, with at most 4 decimals.")
	}
	types := []string{}
	for _, t := range p.EligibleMarketTypes {
		if t = strings.TrimSpace(t); t != "" && len(t) <= 64 && !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	if len(types) == 0 {
		add("eligible_market_types", "market_types_required", "At least one market type the promo counts on.")
	}
	if p.EffectiveFrom.IsZero() {
		add("effective_from", "effective_from_required", "When these terms take effect.")
	}
	if len(problems) > 0 {
		return PromoResult{}, domain.Invalid(problems...)
	}
	slices.Sort(types)
	if err := q.LockKey(ctx, "promo|"+id); err != nil {
		return PromoResult{}, err
	}
	latest, err := store.Optional(q.LatestPromoVersion(ctx, id))
	if err != nil {
		return PromoResult{}, err
	}
	if latest != nil && latest.Name == p.Name && latest.TurnoverMultipleX100 == int32(multiple) &&
		latest.MinPriceBp == minPrice && slices.Equal(latest.EligibleMarketTypes, types) {
		return PromoResult{PromoID: id, Version: latest.Version}, nil // Unchanged: a resend.
	}
	next := int32(1)
	if latest != nil {
		next = latest.Version + 1
		if !p.EffectiveFrom.After(latest.EffectiveFrom) {
			return PromoResult{}, domain.Conflict(domain.Problem{Field: "effective_from", Code: "terms_backdated",
				Message: fmt.Sprintf("New terms apply from after version %d's start (%s): trades already placed keep the terms they were placed under.",
					latest.Version, latest.EffectiveFrom.UTC().Format(time.RFC3339))})
		}
	}
	row, err := q.InsertPromoVersion(ctx, db.InsertPromoVersionParams{
		PromoID: id, Version: next, Name: p.Name, TurnoverMultipleX100: int32(multiple), EligibleMarketTypes: types,
		MinPriceBp: minPrice, EffectiveFrom: p.EffectiveFrom.UTC(), RecordedBy: actor, RecordedAt: now,
	})
	if err != nil {
		return PromoResult{}, err
	}
	return PromoResult{PromoID: id, Version: row.Version, Created: true}, nil
}

// Trade is one trade as the trading platform sends it.
type Trade struct {
	ID         string      `json:"id"`
	CustomerID string      `json:"customer_id"` // Taken from the path in a customer snapshot.
	MarketID   string      `json:"market_id"`
	Side       string      `json:"side"` // buy (back) or sell (lay)
	StakeCents int64       `json:"stake_cents"`
	Price      json.Number `json:"price"` // Decimal price, e.g. 2.1.
	PlacedAt   time.Time   `json:"placed_at"`
	PromoID    *string     `json:"promo_id,omitempty"`
}

// Received is what a batch did.
type Received struct {
	Accepted  int      `json:"accepted"`  // New trades stored.
	Duplicate int      `json:"duplicate"` // Sent before, unchanged.
	Customers []string `json:"customers"` // Customers with new trades: their checks run.
}

// Problems lists every structural error in a batch at once, each naming its trade.
func Problems(batch []Trade, field string) []domain.Problem {
	var problems []domain.Problem
	add := func(i int, name, code, message string) {
		problems = append(problems, domain.Problem{Field: fmt.Sprintf("%s[%d].%s", field, i, name), Code: code, Message: message})
	}
	if len(batch) > MaxBatch {
		return []domain.Problem{{Field: field, Code: "too_many_trades", Message: fmt.Sprintf("Up to %d trades per request.", MaxBatch)}}
	}
	seen := map[string]bool{}
	for i, t := range batch {
		if !idPattern.MatchString(t.ID) {
			add(i, "id", "invalid_id", "Up to 64 letters, digits, dots, colons, dashes or underscores.")
		} else if seen[t.ID] {
			add(i, "id", "duplicate_id", "Each trade once per request.")
		}
		seen[t.ID] = true
		if !idPattern.MatchString(t.CustomerID) {
			add(i, "customer_id", "invalid_customer_id", "The customer's ID, as sent to PUT /ingest/customers.")
		}
		if !idPattern.MatchString(t.MarketID) {
			add(i, "market_id", "invalid_market_id", "The market's ID, as sent to PUT /ingest/markets.")
		}
		if t.Side != "buy" && t.Side != "sell" {
			add(i, "side", "invalid_side", "buy (back) or sell (lay).")
		}
		if t.StakeCents <= 0 {
			add(i, "stake_cents", "invalid_stake", "A positive whole number of cents.")
		}
		if price, err := decimal(string(t.Price), 4); err != nil || price <= 0 {
			add(i, "price", "invalid_price", "A positive decimal price with at most 4 decimals.")
		}
		if t.PlacedAt.IsZero() {
			add(i, "placed_at", "placed_at_required", "When the trade was placed.")
		}
		if t.PromoID != nil && !idPattern.MatchString(*t.PromoID) {
			add(i, "promo_id", "invalid_promo_id", "The promo's ID, as sent to PUT /ingest/promos.")
		}
	}
	return problems
}

// Store writes a validated batch. A trade never changes: the same ID again unchanged is a
// duplicate, and changed is refused. Unknown customers and markets are refused, naming the trade.
func Store(ctx context.Context, q *db.Queries, batch []Trade, field string, now time.Time) (Received, error) {
	if problems := Problems(batch, field); len(problems) > 0 {
		return Received{}, domain.Invalid(problems...)
	}
	marketIDs := []string{}
	for _, t := range batch {
		if !slices.Contains(marketIDs, t.MarketID) {
			marketIDs = append(marketIDs, t.MarketID)
		}
	}
	markets, err := q.MarketsByID(ctx, marketIDs)
	if err != nil {
		return Received{}, err
	}
	known := map[string]bool{}
	for _, m := range markets {
		known[m.ID] = true
	}
	out := Received{Customers: []string{}}
	var problems []domain.Problem
	for i, t := range batch {
		if !known[t.MarketID] {
			problems = append(problems, domain.Problem{Field: fmt.Sprintf("%s[%d].market_id", field, i), Code: "unknown_market",
				Message: "Send the market to PUT /ingest/markets/" + t.MarketID + " first."})
			continue
		}
		price, _ := decimal(string(t.Price), 4)
		stored, err := store.Optional(q.GetTrade(ctx, t.ID))
		if err != nil {
			return Received{}, err
		}
		if stored != nil {
			if stored.CustomerID == t.CustomerID && stored.MarketID == t.MarketID && stored.Side == t.Side &&
				stored.StakeCents == t.StakeCents && stored.PriceBp == price && stored.PlacedAt.Equal(t.PlacedAt) &&
				derefOr(stored.PromoID, "") == derefOr(t.PromoID, "") {
				out.Duplicate++
				continue
			}
			problems = append(problems, domain.Problem{Field: fmt.Sprintf("%s[%d].id", field, i), Code: "trade_changed",
				Message: "Trade " + t.ID + " was sent before with other details. A trade never changes; void its market instead."})
			continue
		}
		customer, err := store.Optional(q.GetCustomer(ctx, t.CustomerID))
		if err != nil {
			return Received{}, err
		}
		if customer == nil {
			problems = append(problems, domain.Problem{Field: fmt.Sprintf("%s[%d].customer_id", field, i), Code: "unknown_customer",
				Message: "Send the customer to PUT /ingest/customers/" + t.CustomerID + " first."})
			continue
		}
		err = q.InsertTrade(ctx, db.InsertTradeParams{
			ID: t.ID, CustomerID: t.CustomerID, MarketID: t.MarketID, Side: t.Side, StakeCents: t.StakeCents,
			PriceBp: price, PlacedAt: t.PlacedAt.UTC(), PromoID: t.PromoID, ReceivedAt: now,
		})
		if err != nil {
			return Received{}, err
		}
		out.Accepted++
		if !slices.Contains(out.Customers, t.CustomerID) {
			out.Customers = append(out.Customers, t.CustomerID)
		}
	}
	if len(problems) > 0 {
		return Received{}, domain.Invalid(problems...) // The caller's transaction rolls the batch back.
	}
	slices.Sort(out.Customers)
	return out, nil
}

// decimal reads a decimal number exactly, scaled by 10^places: "2.1" with 4 places is 21000.
// More decimals than places is refused, never rounded.
func decimal(raw string, places int) (int64, error) {
	raw = strings.TrimSpace(raw)
	whole, fraction, _ := strings.Cut(raw, ".")
	if whole == "" || strings.HasPrefix(whole, "-") || strings.HasPrefix(whole, "+") || len(fraction) > places {
		return 0, fmt.Errorf("not a decimal with at most %d places: %q", places, raw)
	}
	fraction += strings.Repeat("0", places-len(fraction))
	n, err := strconv.ParseInt(whole+fraction, 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Price shows a ten-thousandths price as a decimal.
func Price(bp int64) float64 { return float64(bp) / 10000 }

func derefOr(s *string, fallback string) string {
	if s == nil {
		return fallback
	}
	return *s
}
