-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- Demo mode only: the staff the console acts as. Production users come from the identity service.
-- name: InsertStaffUser :exec
INSERT INTO users (id, role) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING;

-- A withdrawal is a case plus its request; intake inserts both in one transaction.
-- name: InsertWithdrawalCase :exec
INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
VALUES ($1, 'withdrawal', $2, 'received', $3, $4, $4);

-- name: InsertWithdrawal :exec
INSERT INTO withdrawals (
    id, external_reference, customer_id, payout_method_id, amount_cents, currency,
    created_by, requested_at, customer_requested_at, processor
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetWithdrawal :one
SELECT * FROM withdrawal_cases WHERE id = $1;

-- name: GetWithdrawalByReference :one
SELECT * FROM withdrawal_cases WHERE external_reference = $1;

-- The only statement that writes a case's status. Status and assignee change together, so the
-- "assignee exactly when the status needs one" rule holds after every statement.
-- name: MoveCase :exec
UPDATE cases
SET status = $2, assignee_id = $3, status_changed_at = $4
WHERE id = $1;

-- name: ReassignCase :exec
UPDATE cases SET assignee_id = $2 WHERE id = $1;

-- name: ListCustomerWithdrawals :many
SELECT * FROM withdrawal_cases
WHERE customer_id = $1
ORDER BY requested_at DESC, id
LIMIT $2 OFFSET $3;

-- Other withdrawals by the same customer that were not refused, for velocity and history.
-- name: ListPastWithdrawals :many
SELECT * FROM withdrawal_cases
WHERE customer_id = $1
  AND external_reference <> $2
  AND status NOT IN ('rejected', 'failed')
ORDER BY requested_at;

-- Inner join: the database guarantees every non-received withdrawal has a recommendation.
-- name: QueueSummaries :many
SELECT sqlc.embed(w), latest.outcome AS recommendation, latest.sar_reasons
FROM withdrawal_cases w
JOIN LATERAL (
    SELECT r.outcome, r.sar_reasons FROM recommendations r WHERE r.case_id = w.id ORDER BY r.id DESC LIMIT 1
) latest ON true
WHERE w.status = 'queued'
ORDER BY w.customer_requested_at, w.id
LIMIT $1 OFFSET $2;

-- name: ReviewerSummaries :many
SELECT sqlc.embed(w), latest.outcome AS recommendation, latest.sar_reasons
FROM withdrawal_cases w
JOIN LATERAL (
    SELECT r.outcome, r.sar_reasons FROM recommendations r WHERE r.case_id = w.id ORDER BY r.id DESC LIMIT 1
) latest ON true
WHERE w.reviewer_id = $1
ORDER BY w.requested_at DESC, w.id
LIMIT $2 OFFSET $3;

-- name: AllSummaries :many
SELECT sqlc.embed(w), latest.outcome AS recommendation, latest.sar_reasons
FROM withdrawal_cases w
JOIN LATERAL (
    SELECT r.outcome, r.sar_reasons FROM recommendations r WHERE r.case_id = w.id ORDER BY r.id DESC LIMIT 1
) latest ON true
WHERE sqlc.narg('status')::varchar IS NULL OR w.status = sqlc.narg('status')::varchar
ORDER BY w.requested_at DESC, w.id
LIMIT $1 OFFSET $2;

-- name: OpenAssignments :many
SELECT reviewer_id, status, status_changed_at
FROM withdrawal_cases
WHERE status IN ('claimed', 'on_hold')
ORDER BY reviewer_id;

-- name: QueuedSince :many
SELECT customer_requested_at FROM withdrawal_cases WHERE status = 'queued';

-- name: WithdrawalsInStatusSince :many
SELECT * FROM withdrawal_cases
WHERE status = $1 AND status_changed_at <= $2
ORDER BY status_changed_at, id;

-- name: ListCustomerSummaries :many
SELECT sqlc.embed(w), latest.outcome AS recommendation, latest.sar_reasons
FROM withdrawal_cases w
JOIN LATERAL (
    SELECT r.outcome, r.sar_reasons FROM recommendations r WHERE r.case_id = w.id ORDER BY r.id DESC LIMIT 1
) latest ON true
WHERE w.customer_id = $1
ORDER BY w.requested_at DESC, w.id
LIMIT 50;
