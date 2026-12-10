-- name: LatestAuditExport :one
SELECT * FROM audit_exports ORDER BY id DESC LIMIT 1;

-- name: ListAuditExports :many
SELECT * FROM audit_exports ORDER BY id;

-- name: InsertAuditExport :exec
INSERT INTO audit_exports (segment, first_event_id, last_event_id, events, prev_hash, hash, exported_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: AuditEventsToExport :many
-- The next events in id order, old enough that a transaction still open can't commit one with a
-- lower id after this export (the verifier still catches one that does).
SELECT id, to_jsonb(a)::text AS canonical FROM audit_events a
WHERE id > @after_id AND occurred_at < @before::timestamptz
ORDER BY id LIMIT @max_events;

-- name: AuditEventsCanonical :many
-- Events by id as they stand now, for the verifier.
SELECT id, to_jsonb(a)::text AS canonical FROM audit_events a
WHERE id BETWEEN @from_id AND @to_id ORDER BY id;
