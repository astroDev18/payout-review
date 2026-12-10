-- Writes from PUT /ingest/customers/{id}, the only path by which upstream data enters.
-- Each upsert updates a row only if it already belongs to the same customer; otherwise it
-- returns no row, and ingest refuses the snapshot rather than move a record between customers.

-- name: UpsertCustomer :exec
INSERT INTO customers (id, full_name, kyc_status, account_status, balance_cents, created_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET
    full_name      = EXCLUDED.full_name,
    kyc_status     = EXCLUDED.kyc_status,
    account_status = EXCLUDED.account_status,
    balance_cents  = EXCLUDED.balance_cents;

-- name: UpsertPaymentMethod :one
INSERT INTO payment_methods (
    id, customer_id, kind, holder_name, holder_type, fingerprint, ownership_verified, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (id) DO UPDATE SET
    kind               = EXCLUDED.kind,
    holder_name        = EXCLUDED.holder_name,
    holder_type        = EXCLUDED.holder_type,
    fingerprint        = EXCLUDED.fingerprint,
    ownership_verified = EXCLUDED.ownership_verified
WHERE payment_methods.customer_id = EXCLUDED.customer_id
RETURNING id;

-- name: InsertDevice :exec
INSERT INTO customer_devices (customer_id, device_id) VALUES ($1, $2)
ON CONFLICT (customer_id, device_id) DO NOTHING;

-- name: UpsertDeposit :one
INSERT INTO deposits (id, customer_id, payment_method_id, amount_cents, status, created_at,
                      processor, processor_transaction_id)
VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg(processor), sqlc.narg(processor_transaction_id))
ON CONFLICT (id) DO UPDATE SET
    payment_method_id = EXCLUDED.payment_method_id,
    amount_cents      = EXCLUDED.amount_cents,
    status            = EXCLUDED.status,
    -- How the processor knows the deposit: kept once sent, so a later snapshot can't drop it.
    processor                = COALESCE(EXCLUDED.processor, deposits.processor),
    processor_transaction_id = COALESCE(EXCLUDED.processor_transaction_id, deposits.processor_transaction_id)
WHERE deposits.customer_id = EXCLUDED.customer_id
RETURNING id;

-- name: UpsertBet :one
INSERT INTO bets (id, customer_id, stake_cents, status, placed_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET
    stake_cents = EXCLUDED.stake_cents,
    status      = EXCLUDED.status
WHERE bets.customer_id = EXCLUDED.customer_id
RETURNING id;

-- name: UpsertBonus :one
INSERT INTO bonuses (
    id, customer_id, amount_cents, wagering_required_cents, wagered_cents, status, granted_at, promo_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (id) DO UPDATE SET
    amount_cents            = EXCLUDED.amount_cents,
    wagering_required_cents = EXCLUDED.wagering_required_cents,
    wagered_cents           = EXCLUDED.wagered_cents,
    status                  = EXCLUDED.status,
    -- Once sent, a bonus's promo is kept: resending without it doesn't drop it.
    promo_id                = coalesce(EXCLUDED.promo_id, bonuses.promo_id)
WHERE bonuses.customer_id = EXCLUDED.customer_id
RETURNING id;

-- name: UpsertRiskAlert :one
INSERT INTO risk_alerts (id, customer_id, kind, status, created_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET
    kind   = EXCLUDED.kind,
    status = EXCLUDED.status
WHERE risk_alerts.customer_id = EXCLUDED.customer_id
RETURNING id;

-- name: UpsertPayoutHistory :one
INSERT INTO payout_history (id, customer_id, payment_method_id, amount_cents, requested_at, paid_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET
    payment_method_id = EXCLUDED.payment_method_id,
    amount_cents      = EXCLUDED.amount_cents,
    requested_at      = EXCLUDED.requested_at,
    paid_at           = EXCLUDED.paid_at
WHERE payout_history.customer_id = EXCLUDED.customer_id
RETURNING id;

-- A ledger entry never changes once written: a resend inserts nothing, and the caller compares.
-- name: InsertLedgerEntry :exec
INSERT INTO ledger_entries (
    external_id, customer_id, kind, amount_cents, deposit_id, bet_id, bonus_id,
    withdrawal_reference, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (external_id) DO NOTHING;

-- name: GetLedgerEntryByExternalID :one
SELECT * FROM ledger_entries WHERE external_id = $1;

-- The customer's login at the identity service, so they can see their own withdrawals.
-- name: InsertCustomerLogin :exec
INSERT INTO users (id, role, customer_id) VALUES ($1, 'customer', $2)
ON CONFLICT DO NOTHING;

-- name: InsertIngestEvent :exec
INSERT INTO ingest_events (customer_id, actor_id, trace_id, body_hash, counts)
VALUES ($1, $2, $3, $4, $5);

-- name: ListIngestEvents :many
SELECT * FROM ingest_events WHERE customer_id = $1 ORDER BY id;

-- Adds a status change only when the status differs from the latest on file. With no time sent,
-- a row's first status dates from the row's creation, and a later change from now.
-- name: RecordStatus :exec
INSERT INTO status_history (customer_id, subject, subject_id, status, since)
SELECT sqlc.arg('customer_id')::varchar, sqlc.arg('subject')::varchar, sqlc.arg('subject_id')::varchar,
       sqlc.arg('status')::varchar,
       COALESCE(sqlc.narg('since')::timestamptz,
                CASE WHEN latest.status IS NULL THEN sqlc.arg('created_at')::timestamptz ELSE now() END)
FROM (SELECT 1) AS one
LEFT JOIN LATERAL (
    SELECT h.status FROM status_history h
    WHERE h.customer_id = sqlc.arg('customer_id')::varchar AND h.subject = sqlc.arg('subject')::varchar
      AND h.subject_id = sqlc.arg('subject_id')::varchar
    ORDER BY h.since DESC, h.id DESC LIMIT 1
) latest ON true
WHERE latest.status IS DISTINCT FROM sqlc.arg('status')::varchar;
