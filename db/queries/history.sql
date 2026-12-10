-- name: InsertRecommendation :one
INSERT INTO recommendations (
    case_id, outcome, policy_version, checks, sar_reasons, narrative, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: LatestRecommendation :one
SELECT * FROM recommendations WHERE case_id = $1 ORDER BY id DESC LIMIT 1;

-- name: ListRecommendations :many
SELECT * FROM recommendations WHERE case_id = $1 ORDER BY id;

-- name: SarCandidates :many
SELECT sqlc.embed(w), flagged.first_flagged_at, flagged.reasons
FROM withdrawal_cases w
JOIN (
    SELECT r.case_id,
           min(r.created_at)::timestamptz AS first_flagged_at,
           array_agg(DISTINCT reason ORDER BY reason)::text[] AS reasons
    FROM recommendations r, unnest(r.sar_reasons) AS reason
    GROUP BY r.case_id
) flagged ON flagged.case_id = w.id
ORDER BY flagged.first_flagged_at DESC, w.id
LIMIT $1 OFFSET $2;

-- name: InsertDecision :one
INSERT INTO decisions (
    case_id, outcome, recommendation_id, overrode, note, decided_by, decided_at
) VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetDecision :one
SELECT * FROM decisions WHERE case_id = $1;

-- name: ListDecisions :many
SELECT sqlc.embed(d), w.external_reference, w.customer_id, w.amount_cents,
       r.outcome AS recommendation
FROM decisions d
JOIN withdrawals w ON w.id = d.case_id
JOIN recommendations r ON r.id = d.recommendation_id
ORDER BY d.decided_at DESC, d.id DESC
LIMIT $1 OFFSET $2;

-- name: InsertAuditEvent :exec
INSERT INTO audit_events (case_id, actor_id, action, trace_id, details)
VALUES ($1, $2, $3, $4, $5);

-- name: ListAuditEvents :many
SELECT sqlc.embed(a), u.role AS actor_role
FROM audit_events a
JOIN users u ON u.id = a.actor_id
WHERE a.case_id = $1
ORDER BY a.id;

-- Action, time and role only: details hold notes and evidence, so support never loads them.
-- name: ListSteps :many
SELECT a.action, a.occurred_at, u.role AS actor_role
FROM audit_events a
JOIN users u ON u.id = a.actor_id
WHERE a.case_id = $1
ORDER BY a.id;

-- name: InsertProviderEvent :one
INSERT INTO provider_events (
    event_id, withdrawal_id, reported_withdrawal_id, reported_status, failure_code, reported_at,
    body_hash, outcome, adapter, raw_status
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (event_id) DO NOTHING
RETURNING *;

-- name: GetProviderEvent :one
SELECT * FROM provider_events WHERE event_id = $1;

-- name: ListProviderEvents :many
SELECT * FROM provider_events WHERE withdrawal_id = $1 ORDER BY id;

-- name: RefusedProviderEvents :many
SELECT * FROM provider_events
WHERE outcome IN ('refused_unknown_status', 'refused_unknown_withdrawal', 'refused_illegal_transition')
ORDER BY received_at DESC, id DESC
LIMIT $1;

-- name: InsertFinding :one
INSERT INTO reconciliation_findings (withdrawal_id, kind, status_at_detection, message, detected_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (withdrawal_id, kind) DO NOTHING
RETURNING *;

-- A finding is open while the withdrawal hasn't moved since it was flagged.
-- name: OpenFindings :many
SELECT f.* FROM reconciliation_findings f
JOIN withdrawal_cases w ON w.id = f.withdrawal_id
WHERE w.status = f.status_at_detection
ORDER BY f.detected_at, f.id
LIMIT $1;

-- name: OpenFindingMessages :many
SELECT f.message FROM reconciliation_findings f
JOIN withdrawal_cases w ON w.id = f.withdrawal_id
WHERE f.withdrawal_id = $1 AND w.status = f.status_at_detection
ORDER BY f.id;

-- name: ReserveIdempotencyKey :one
INSERT INTO idempotency_keys (caller_id, key, body_hash, withdrawal_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING
RETURNING withdrawal_id;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys WHERE caller_id = $1 AND key = $2;
