-- Reads for the backtest, which scores thousands of past withdrawals at once. Each query takes
-- a batch of customers, so a 50,000-row file needs a few hundred round trips, not half a million.

-- name: CustomersIn :many
SELECT * FROM customers WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: DepositsIn :many
SELECT * FROM deposits WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY created_at, id;

-- name: BetsIn :many
SELECT * FROM bets WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY placed_at, id;

-- name: LedgerEntriesIn :many
SELECT * FROM ledger_entries WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY id;

-- name: BonusesIn :many
SELECT * FROM bonuses WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY id;

-- name: RiskAlertsIn :many
SELECT * FROM risk_alerts WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY id;

-- name: PayoutHistoryIn :many
SELECT * FROM payout_history WHERE customer_id = ANY(sqlc.arg('ids')::text[]) ORDER BY requested_at, id;

-- name: PastWithdrawalsIn :many
SELECT customer_id, external_reference, amount_cents, requested_at, status, status_changed_at
FROM withdrawal_cases
WHERE customer_id = ANY(sqlc.arg('ids')::text[]) AND status NOT IN ('rejected', 'failed')
ORDER BY requested_at;

-- name: StatusHistoryIn :many
SELECT * FROM status_history WHERE customer_id = ANY(sqlc.arg('ids')::text[])
ORDER BY customer_id, subject, subject_id, since, id;

-- Other customers' cards and accounts with the same fingerprint as one of these customers'.
-- name: SharedPaymentMethodsIn :many
SELECT own.customer_id AS owner_id, own.created_at AS own_created_at, sqlc.embed(other)
FROM payment_methods own
JOIN payment_methods other ON other.fingerprint = own.fingerprint AND other.customer_id <> own.customer_id
WHERE own.customer_id = ANY(sqlc.arg('ids')::text[])
ORDER BY own.customer_id, other.customer_id, other.id;

-- name: SharedDevicesIn :many
SELECT own.customer_id AS owner_id, other.customer_id, other.device_id
FROM customer_devices own
JOIN customer_devices other ON other.device_id = own.device_id AND other.customer_id <> own.customer_id
WHERE own.customer_id = ANY(sqlc.arg('ids')::text[])
ORDER BY own.customer_id, other.customer_id, other.device_id;

-- By ID, whoever holds them: a payout to someone else's card is for the checks to judge.
-- name: PaymentMethodsByID :many
SELECT * FROM payment_methods WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: DepositsByID :many
SELECT * FROM deposits WHERE id = ANY(sqlc.arg('ids')::text[]);
