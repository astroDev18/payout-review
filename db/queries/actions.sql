-- Account actions (internal/actions): proposals, approvals, write-backs and reconcile.

-- name: GetActionRule :one
SELECT * FROM account_action_rules WHERE category = $1;

-- name: InsertAccountAction :one
INSERT INTO account_actions (
    id, action, flag, note, category, customer_id, proposed_from, proposed_by, proposed_at,
    reason, evidence, evidence_hash, withdrawal_ids, bonus_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetAccountAction :one
SELECT sqlc.embed(a), sqlc.embed(c) FROM account_actions a JOIN cases c ON c.id = a.id WHERE a.id = $1;

-- Actions on a customer not yet settled: proposed, being reviewed, or approved and not yet
-- confirmed by the operator's system.
-- name: OpenActionsForCustomer :many
SELECT sqlc.embed(a), sqlc.embed(c) FROM account_actions a
JOIN cases c ON c.id = a.id
LEFT JOIN write_backs w ON w.action_id = a.id
WHERE a.customer_id = $1
  AND (c.status IN ('proposed', 'claimed')
       OR (c.status = 'approved' AND coalesce(w.state, 'pending') NOT IN ('applied', 'already_in_state')))
ORDER BY a.proposed_at, a.id;

-- name: ListAccountActions :many
SELECT sqlc.embed(a), sqlc.embed(c),
       w.state AS write_back_state, w.attempts AS write_back_attempts, w.last_error AS write_back_error
FROM account_actions a
JOIN cases c ON c.id = a.id
LEFT JOIN write_backs w ON w.action_id = a.id
WHERE c.status = ANY(sqlc.arg(statuses)::text[])
ORDER BY a.proposed_at DESC, a.id
LIMIT sqlc.arg(max_rows);

-- name: ActionsProposedFrom :many
SELECT sqlc.embed(a), sqlc.embed(c) FROM account_actions a JOIN cases c ON c.id = a.id
WHERE a.proposed_from = $1 ORDER BY a.proposed_at, a.id;

-- Document cases still open for a customer: an unrestrict waits for them, or an override note.
-- name: OpenDocumentCasesForCustomer :many
SELECT id, status, opened_at FROM cases
WHERE customer_id = $1 AND case_type = 'document_request' AND status IN ('requested', 'received', 'under_review')
ORDER BY opened_at, id;

-- name: InsertWriteBack :one
INSERT INTO write_backs (action_id, idempotency_key, mode, state, next_attempt_at, created_at)
VALUES ($1, $2, $3, $4, $5, $5)
RETURNING *;

-- name: GetWriteBack :one
SELECT * FROM write_backs WHERE action_id = $1;

-- Leases due write-backs to one worker, so two never send the same one at once. The call to the
-- operator happens after this commits; the result is recorded in a new transaction.
-- name: LeaseDueWriteBacks :many
UPDATE write_backs SET leased_until = sqlc.arg(lease_until)
WHERE action_id IN (
    SELECT w.action_id FROM write_backs w
    WHERE w.state = 'pending' AND w.next_attempt_at <= sqlc.arg(now)
      AND (w.leased_until IS NULL OR w.leased_until < sqlc.arg(now))
    ORDER BY w.next_attempt_at, w.action_id
    LIMIT sqlc.arg(max_rows)
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: GetWriteBackForUpdate :one
SELECT * FROM write_backs WHERE action_id = $1 FOR UPDATE;

-- name: RecordWriteBackResult :exec
UPDATE write_backs
SET state = $2, attempts = $3, next_attempt_at = $4, leased_until = NULL, last_error = $5,
    response = $6, applied_at = $7, failed_case_id = $8
WHERE action_id = $1;

-- name: ConfirmWriteBackManually :exec
UPDATE write_backs SET state = $2, applied_at = $3, confirmed_by = $4, leased_until = NULL, last_error = NULL
WHERE action_id = $1;

-- Every action the operator confirmed, oldest first: reconcile replays them into the state
-- each account should be in.
-- name: ConfirmedActions :many
SELECT sqlc.embed(a), w.applied_at FROM account_actions a
JOIN write_backs w ON w.action_id = a.id
WHERE w.state IN ('applied', 'already_in_state') AND a.action IN ('restrict', 'unrestrict', 'add_flag')
ORDER BY w.applied_at, a.id;

-- name: WriteBackHealth :one
SELECT count(*) FILTER (WHERE state = 'pending')::bigint AS pending,
       count(*) FILTER (WHERE state = 'awaiting_person')::bigint AS awaiting_person,
       count(*) FILTER (WHERE state IN ('failed', 'customer_closed'))::bigint AS failed,
       count(*) FILTER (WHERE state IN ('applied', 'already_in_state'))::bigint AS applied,
       coalesce(min(created_at) FILTER (WHERE state = 'pending'), 'epoch'::timestamptz)::timestamptz AS oldest_pending
FROM write_backs;

-- name: InsertAccountFinding :one
INSERT INTO account_findings (customer_id, action_id, field, expected, actual, message, detected_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (customer_id, field, expected, actual) DO NOTHING
RETURNING *;

-- name: ListAccountFindings :many
SELECT * FROM account_findings ORDER BY detected_at DESC, id DESC LIMIT $1;

-- name: AccountFindingsForCustomer :many
SELECT * FROM account_findings WHERE customer_id = $1 ORDER BY detected_at DESC, id DESC;

-- The simulated operator admin (sim_admin_*): only the simulator reads and writes these.

-- name: SimAdminAccount :one
SELECT * FROM sim_admin_accounts WHERE customer_id = $1 FOR UPDATE;

-- name: SimAdminUpsertAccount :exec
INSERT INTO sim_admin_accounts (customer_id, status, flags, notes, updated_at, voided_bonuses)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (customer_id) DO UPDATE
SET status = EXCLUDED.status, flags = EXCLUDED.flags, notes = EXCLUDED.notes, updated_at = EXCLUDED.updated_at,
    voided_bonuses = EXCLUDED.voided_bonuses;

-- name: SimAdminRequest :one
SELECT * FROM sim_admin_requests WHERE idempotency_key = $1;

-- name: SimAdminInsertRequest :exec
INSERT INTO sim_admin_requests (idempotency_key, customer_id, request, response, received_at)
VALUES ($1, $2, $3, $4, $5);

-- name: SimAdminCountRequests :one
SELECT count(*)::bigint FROM sim_admin_requests WHERE customer_id = $1;

-- name: SimAdminAccounts :many
SELECT * FROM sim_admin_accounts ORDER BY updated_at DESC, customer_id LIMIT $1;
