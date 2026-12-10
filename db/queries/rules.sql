-- name: LatestPolicyVersion :one
SELECT * FROM policy_versions WHERE case_type = $1 ORDER BY version DESC LIMIT 1;

-- name: ListPolicyVersions :many
SELECT * FROM policy_versions WHERE case_type = $1 ORDER BY version DESC LIMIT $2;

-- name: InsertPolicyVersion :one
INSERT INTO policy_versions (
    case_type, version, label, thresholds, auto_hold_enabled, auto_clear_enabled,
    auto_clear_max_cents, auto_clear_daily_cents, automation_paused, signed_by, note,
    published_by, published_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: ListReasonCodes :many
SELECT reason_code FROM reason_codes WHERE case_type = $1 ORDER BY reason_code;

-- The newest version of each reason's procedure.
-- name: CurrentProcedures :many
SELECT DISTINCT ON (reason_code) *
FROM procedure_versions
WHERE case_type = $1
ORDER BY reason_code, version DESC;

-- name: ProcedureHistory :many
SELECT * FROM procedure_versions
WHERE case_type = $1 AND reason_code = $2
ORDER BY version DESC;

-- name: InsertProcedureVersion :one
INSERT INTO procedure_versions (
    case_type, reason_code, version, verify, where_to_look, what_to_do, escalate_when, note,
    source, suggested_by, sop_excerpt, published_by, published_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: InsertDecisionProcedure :exec
INSERT INTO decision_procedures (decision_id, procedure_version_id) VALUES ($1, $2);

-- name: DecisionProcedureIDs :many
SELECT procedure_version_id FROM decision_procedures WHERE decision_id = $1 ORDER BY procedure_version_id;

-- Open withdrawals per reason code in their latest recommendation: what a missing procedure costs.
-- name: OpenCasesByReason :many
SELECT (reason ->> 'code')::text AS reason_code, count(DISTINCT w.id)::int AS open_cases
FROM withdrawal_cases w
JOIN LATERAL (
    SELECT r.checks FROM recommendations r WHERE r.case_id = w.id ORDER BY r.id DESC LIMIT 1
) latest ON true
CROSS JOIN LATERAL jsonb_array_elements(latest.checks) AS c(check_result)
CROSS JOIN LATERAL jsonb_array_elements(c.check_result -> 'reasons') AS reason
WHERE w.status IN ('received', 'queued', 'claimed', 'on_hold')
GROUP BY 1;

-- Decided withdrawals whose recommendation shared reason codes with this one, most shared first.
-- name: SimilarDecidedCases :many
WITH decided AS (
    SELECT d.id AS decision_id,
           array_agg(DISTINCT (reason ->> 'code')::text ORDER BY (reason ->> 'code')::text) AS codes
    FROM decisions d
    JOIN recommendations r ON r.id = d.recommendation_id
    CROSS JOIN LATERAL jsonb_array_elements(r.checks) AS c(check_result)
    CROSS JOIN LATERAL jsonb_array_elements(c.check_result -> 'reasons') AS reason
    WHERE d.case_id <> sqlc.arg(case_id)::uuid
    GROUP BY d.id
)
SELECT d.case_id, w.external_reference, d.outcome, d.note, d.decided_by, d.decided_at,
       decided.codes::text[] AS reason_codes,
       cardinality(ARRAY(
           SELECT unnest(decided.codes) INTERSECT SELECT unnest(sqlc.arg(codes)::text[])
       ))::int AS shared
FROM decided
JOIN decisions d ON d.id = decided.decision_id
JOIN withdrawals w ON w.id = d.case_id
WHERE decided.codes && sqlc.arg(codes)::text[]
ORDER BY shared DESC, d.decided_at DESC, d.id DESC
LIMIT 5;

-- The most recent withdrawals, for previewing a threshold change against real cases.
-- name: RecentWithdrawalCases :many
SELECT * FROM withdrawal_cases
WHERE requested_at >= $1
ORDER BY requested_at DESC, id
LIMIT $2;
