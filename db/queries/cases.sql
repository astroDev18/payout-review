-- Cases of every type, and the state machines they follow (case_types, case_statuses,
-- case_transitions: defined once, in migration 00003, and read by both the code and the triggers).

-- name: GetCase :one
SELECT * FROM cases WHERE id = $1;

-- Locks the case until the transaction ends, so concurrent moves on one case queue up.
-- name: GetCaseForUpdate :one
SELECT * FROM cases WHERE id = $1 FOR UPDATE;

-- name: GetCaseTransition :one
SELECT * FROM case_transitions
WHERE case_type = $1 AND from_status = $2 AND to_status = $3;

-- name: GetCaseStatus :one
SELECT * FROM case_statuses WHERE case_type = $1 AND status = $2;

-- name: ListCaseTransitions :many
SELECT * FROM case_transitions ORDER BY case_type, from_status, to_status;

-- The unified queue, a page at a time, longest-waiting first. The page's IDs are found first and
-- only those rows get their recommendation, so a deep page costs what the first one does. `after`
-- is the last row of the previous page (keyset); `open` splits on the final statuses passed in.
-- name: ListCaseSummaries :many
WITH page AS (
    SELECT c.id, COALESCE(w.customer_requested_at, c.opened_at) AS waiting_since
    FROM cases c
    LEFT JOIN withdrawals w ON w.id = c.id
    WHERE (sqlc.narg('case_type')::varchar IS NULL OR c.case_type = sqlc.narg('case_type')::varchar)
      AND (sqlc.narg('status')::varchar IS NULL OR c.status = sqlc.narg('status')::varchar)
      AND (sqlc.narg('assignee_id')::varchar IS NULL OR c.assignee_id = sqlc.narg('assignee_id')::varchar)
      AND (sqlc.narg('customer_id')::varchar IS NULL OR c.customer_id = sqlc.narg('customer_id')::varchar)
      -- A reviewer sees unclaimed work and their own, never a colleague's.
      AND (sqlc.narg('visible_to')::varchar IS NULL OR c.assignee_id IS NULL OR c.assignee_id = sqlc.narg('visible_to')::varchar)
      AND (sqlc.narg('open')::boolean IS NULL OR (c.status <> ALL (sqlc.arg('final_statuses')::text[])) = sqlc.narg('open')::boolean)
      AND (sqlc.narg('unclaimed')::boolean IS NULL OR (c.assignee_id IS NULL) = sqlc.narg('unclaimed')::boolean)
      AND (sqlc.narg('ids')::uuid[] IS NULL OR c.id = ANY (sqlc.narg('ids')::uuid[]))
      AND (sqlc.narg('after_waiting')::timestamptz IS NULL
           OR (COALESCE(w.customer_requested_at, c.opened_at), c.id) > (sqlc.narg('after_waiting')::timestamptz, sqlc.narg('after_id')::uuid))
    ORDER BY 2, c.id
    LIMIT $1 OFFSET $2
)
SELECT sqlc.embed(c),
       w.external_reference, w.amount_cents,
       p.waiting_since::timestamptz AS waiting_since,
       COALESCE(r.outcome, '')::varchar AS recommendation,
       COALESCE(r.sar_reasons, '{}')::text[] AS sar_reasons,
       COALESCE(r.checks, 'null')::jsonb AS checks
FROM page p
JOIN cases c ON c.id = p.id
LEFT JOIN withdrawals w ON w.id = c.id
LEFT JOIN LATERAL (
    SELECT outcome, sar_reasons, checks FROM recommendations WHERE case_id = c.id ORDER BY id DESC LIMIT 1
) r ON true
ORDER BY p.waiting_since, c.id;

-- The queue's counts, for the summary cards and each tab's total, in one pass.
-- name: CaseOverview :one
SELECT
    count(*) FILTER (WHERE x.open)::bigint AS open,
    count(*) FILTER (WHERE x.open AND x.assignee_id = sqlc.arg('me')::varchar)::bigint AS mine,
    count(*) FILTER (WHERE x.open AND x.assignee_id IS NULL)::bigint AS unclaimed,
    count(*) FILTER (WHERE NOT x.open)::bigint AS handled,
    count(*) FILTER (WHERE NOT x.open AND x.status_changed_at >= sqlc.arg('today_from')::timestamptz)::bigint AS handled_today,
    count(*) FILTER (WHERE NOT x.open AND x.status_changed_at >= sqlc.arg('today_from')::timestamptz
                     AND x.assignee_id = sqlc.arg('me')::varchar)::bigint AS handled_today_by_me,
    -- Epoch zero when nothing is waiting: the caller shows no wait then.
    COALESCE(min(x.waiting_since) FILTER (WHERE x.open AND x.assignee_id IS NULL), 'epoch')::timestamptz AS oldest_unclaimed
FROM (
    SELECT c.assignee_id, c.status_changed_at, COALESCE(w.customer_requested_at, c.opened_at) AS waiting_since,
           c.status <> ALL (sqlc.arg('final_statuses')::text[]) AS open
    FROM cases c
    LEFT JOIN withdrawals w ON w.id = c.id
    WHERE (sqlc.narg('case_type')::varchar IS NULL OR c.case_type = sqlc.narg('case_type')::varchar)
      AND (sqlc.narg('visible_to')::varchar IS NULL OR c.assignee_id IS NULL OR c.assignee_id = sqlc.narg('visible_to')::varchar)
) x;

-- name: CaseTypesInUse :many
SELECT DISTINCT case_type FROM cases ORDER BY case_type;

-- The claim move for a case type: the one move from an unowned status to an owned one.
-- name: ClaimTransition :one
SELECT t.* FROM case_transitions t
JOIN case_statuses s_from ON s_from.case_type = t.case_type AND s_from.status = t.from_status
JOIN case_statuses s_to ON s_to.case_type = t.case_type AND s_to.status = t.to_status
WHERE t.case_type = $1 AND t.from_status = $2 AND NOT s_from.needs_assignee AND s_to.needs_assignee;
