-- Markets.

-- name: GetMarket :one
SELECT * FROM markets WHERE id = $1;

-- name: GetMarketForUpdate :one
SELECT * FROM markets WHERE id = $1 FOR UPDATE;

-- name: InsertMarket :exec
INSERT INTO markets (id, name, market_type, status, voided_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateMarket :exec
UPDATE markets SET name = $2, status = $3, voided_at = $4, updated_at = $5 WHERE id = $1;

-- name: MarketsByID :many
SELECT * FROM markets WHERE id = ANY(@ids::varchar[]);

-- name: CustomersToRecheckAfterVoid :many
-- Who a voided market can change: customers whose promo trades were on it (their turnover drops),
-- and customers with an open trade review that cites it.
SELECT DISTINCT t.customer_id FROM trades t
WHERE t.market_id = @market_id AND (t.promo_id IS NOT NULL OR EXISTS (
    SELECT 1 FROM trade_reviews r JOIN cases c ON c.id = r.id
    WHERE r.customer_id = t.customer_id AND c.status <> 'decided'))
ORDER BY t.customer_id;

-- Promo terms.

-- name: LatestPromoVersion :one
SELECT * FROM promo_versions WHERE promo_id = $1 ORDER BY version DESC LIMIT 1;

-- name: InsertPromoVersion :one
INSERT INTO promo_versions (
    promo_id, version, name, turnover_multiple_x100, eligible_market_types, min_price_bp, effective_from,
    recorded_by, recorded_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: PromoVersions :many
SELECT * FROM promo_versions WHERE promo_id = ANY(@promo_ids::varchar[]) ORDER BY promo_id, version;

-- name: ListPromoVersions :many
SELECT * FROM promo_versions ORDER BY promo_id, version;

-- Trades.

-- name: GetTrade :one
SELECT * FROM trades WHERE id = $1;

-- name: InsertTrade :exec
INSERT INTO trades (id, customer_id, market_id, side, stake_cents, price_bp, placed_at, promo_id, received_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: CustomerTradesSince :many
-- A customer's trades from a moment on, oldest first: the window the checks judge.
SELECT * FROM trades WHERE customer_id = $1 AND placed_at >= $2 ORDER BY placed_at, id;

-- name: CustomerPromoTrades :many
-- Every trade a customer tagged with these promos, however old: turnover counts the whole promo.
SELECT * FROM trades WHERE customer_id = $1 AND promo_id = ANY(@promo_ids::varchar[]) ORDER BY placed_at, id;

-- name: TradesOnMarketsBy :many
-- Linked customers' trades on the same markets, read by the (market, customer) index.
SELECT * FROM trades
WHERE market_id = ANY(@market_ids::varchar[]) AND customer_id = ANY(@customer_ids::varchar[])
ORDER BY placed_at, id;

-- Other customers linked to this one, by a shared device, payment method (fingerprint) or address.

-- name: LinkedByDevice :many
SELECT DISTINCT other.customer_id FROM customer_devices mine
JOIN customer_devices other ON other.device_id = mine.device_id AND other.customer_id <> mine.customer_id
WHERE mine.customer_id = $1;

-- name: LinkedByPaymentMethod :many
SELECT DISTINCT other.customer_id FROM payment_methods mine
JOIN payment_methods other ON other.fingerprint = mine.fingerprint AND other.customer_id <> mine.customer_id
WHERE mine.customer_id = $1;

-- name: LinkedByAddress :many
SELECT DISTINCT other.id FROM customers mine
JOIN customers other ON other.address_key = mine.address_key AND other.id <> mine.id
WHERE mine.id = $1 AND mine.address_key IS NOT NULL;

-- name: PromoBonuses :many
-- A customer's bonuses granted under a promo.
SELECT * FROM bonuses WHERE customer_id = $1 AND promo_id IS NOT NULL ORDER BY granted_at, id;

-- name: CustomerBonus :one
SELECT * FROM bonuses WHERE customer_id = $1 AND id = $2;

-- Trade policy.

-- name: LatestTradePolicy :one
SELECT * FROM trade_policy_versions ORDER BY version DESC LIMIT 1;

-- name: ListTradePolicies :many
SELECT * FROM trade_policy_versions ORDER BY version DESC;

-- name: InsertTradePolicy :one
INSERT INTO trade_policy_versions (version, thresholds, note, published_by, published_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- Trade reviews.

-- name: InsertTradeReview :exec
INSERT INTO trade_reviews (id, customer_id, group_id, opened_at) VALUES ($1, $2, $3, $4);

-- name: GetTradeReview :one
SELECT sqlc.embed(r), sqlc.embed(c) FROM trade_reviews r JOIN cases c ON c.id = r.id WHERE r.id = $1;

-- name: OpenTradeReviewForCustomer :one
-- At most one open review per customer: new findings join it as another run.
SELECT r.* FROM trade_reviews r JOIN cases c ON c.id = r.id
WHERE r.customer_id = $1 AND c.status <> 'decided'
ORDER BY r.opened_at LIMIT 1;

-- name: OpenTradeReviewsForCustomer :many
SELECT r.id, r.opened_at, c.status, r.escalated_to, r.sla_due_at FROM trade_reviews r JOIN cases c ON c.id = r.id
WHERE r.customer_id = $1 AND c.status <> 'decided'
ORDER BY r.opened_at;

-- name: TradeReviewsInGroup :many
SELECT sqlc.embed(r), sqlc.embed(c) FROM trade_reviews r JOIN cases c ON c.id = r.id
WHERE r.group_id = $1 ORDER BY r.opened_at, r.id;

-- name: ListTradeReviews :many
SELECT sqlc.embed(r), sqlc.embed(c) FROM trade_reviews r JOIN cases c ON c.id = r.id
WHERE c.status = ANY(@statuses::varchar[])
ORDER BY r.opened_at DESC
LIMIT 200;

-- name: RecordEscalation :exec
UPDATE trade_reviews SET escalated_to = $2, escalated_by = $3, escalated_at = $4, escalation_note = $5, sla_due_at = $6
WHERE id = $1;

-- name: RecordTradeDecision :exec
UPDATE trade_reviews SET outcome = $2, decided_by = $3, decided_at = $4, decision_note = $5 WHERE id = $1;

-- name: InsertTradeCheckRun :one
INSERT INTO trade_check_runs (case_id, ran_at, trigger, policy_version, failed, results)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: LatestTradeCheckRun :one
SELECT * FROM trade_check_runs WHERE case_id = $1 ORDER BY id DESC LIMIT 1;

-- name: TradeCheckRuns :many
SELECT * FROM trade_check_runs WHERE case_id = $1 ORDER BY id;

-- name: OverdueEscalations :one
SELECT count(*) FROM trade_reviews r JOIN cases c ON c.id = r.id
WHERE c.status = 'escalated' AND r.sla_due_at < @now::timestamptz;

-- Escalation notices.

-- name: InsertTradeNotification :exec
INSERT INTO trade_notifications (case_id, channel, text, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $4);

-- name: DueTradeNotifications :many
SELECT * FROM trade_notifications WHERE sent_at IS NULL AND next_attempt_at <= $1 ORDER BY id LIMIT 50;

-- name: GetTradeNotificationForUpdate :one
SELECT * FROM trade_notifications WHERE id = $1 FOR UPDATE;

-- name: RecordTradeNotificationSent :exec
UPDATE trade_notifications SET sent_at = $2, attempts = attempts + 1, last_error = NULL WHERE id = $1;

-- name: RecordTradeNotificationFailed :exec
UPDATE trade_notifications SET attempts = attempts + 1, next_attempt_at = $2, last_error = $3 WHERE id = $1;

-- name: CaseTradeNotifications :many
SELECT * FROM trade_notifications WHERE case_id = $1 ORDER BY id;

-- name: UsersWithRole :many
SELECT * FROM users WHERE role = $1 ORDER BY id;
