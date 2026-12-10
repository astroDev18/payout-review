-- name: OpenCasesWithUnrecognized :many
-- Open withdrawal cases whose latest recommendation names an unrecognised value.
SELECT c.id, c.customer_id, c.opened_at, r.checks FROM cases c
JOIN LATERAL (SELECT checks FROM recommendations WHERE case_id = c.id ORDER BY id DESC LIMIT 1) r ON true
WHERE c.case_type = 'withdrawal' AND c.status IN ('queued', 'claimed', 'on_hold')
  AND r.checks::text LIKE '%unrecognized_state%'
ORDER BY c.opened_at;

-- name: StatusHistoryOf :many
-- A record's statuses, newest first: the one before the unrecognised word is its previous status.
SELECT status, since FROM status_history WHERE subject = $1 AND subject_id = $2 ORDER BY since DESC, id DESC;

-- name: FirstSeenStatus :one
-- When a word first appeared in a field, on any record.
SELECT min(since)::timestamptz FROM status_history WHERE subject = $1 AND status = $2;
