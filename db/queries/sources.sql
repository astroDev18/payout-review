-- Reads from the upstream mirrors. Only ingest (ingest.sql) writes to them.

-- name: GetCustomer :one
SELECT * FROM customers WHERE id = $1;

-- name: GetPaymentMethod :one
SELECT * FROM payment_methods WHERE id = $1;

-- name: ListDeposits :many
SELECT * FROM deposits WHERE customer_id = $1 ORDER BY created_at, id;

-- name: ListBets :many
SELECT * FROM bets WHERE customer_id = $1 ORDER BY placed_at, id;

-- name: ListLedgerEntries :many
SELECT * FROM ledger_entries WHERE customer_id = $1 ORDER BY id;

-- name: ListBonuses :many
SELECT * FROM bonuses WHERE customer_id = $1 ORDER BY id;

-- name: ListRiskAlerts :many
SELECT * FROM risk_alerts WHERE customer_id = $1 ORDER BY id;

-- name: ListPayoutHistory :many
SELECT * FROM payout_history WHERE customer_id = $1 ORDER BY requested_at, id;

-- Other customers holding a card or account with the same fingerprint as one of this
-- customer's methods, or as the payout method.
-- name: SharedPaymentMethods :many
SELECT other.* FROM payment_methods other
WHERE other.customer_id <> sqlc.arg('customer_id')
  AND (other.fingerprint IN (
           SELECT own.fingerprint FROM payment_methods own WHERE own.customer_id = sqlc.arg('customer_id'))
       OR other.fingerprint = sqlc.arg('payout_fingerprint'))
ORDER BY other.customer_id, other.id;

-- name: SharedDevices :many
SELECT other.* FROM customer_devices other
WHERE other.customer_id <> sqlc.arg('customer_id')
  AND other.device_id IN (
      SELECT own.device_id FROM customer_devices own WHERE own.customer_id = sqlc.arg('customer_id'))
ORDER BY other.customer_id, other.device_id;
