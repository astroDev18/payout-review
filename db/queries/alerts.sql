-- Alerts (internal/alerts): intake, triage, enrichment and the Slack outbox.

-- name: LatestAlertPolicy :one
SELECT * FROM alert_policy_versions ORDER BY version DESC LIMIT 1;

-- name: ListAlertPolicies :many
SELECT * FROM alert_policy_versions ORDER BY version DESC;

-- name: InsertAlertPolicy :one
INSERT INTO alert_policy_versions (version, severities, sla_minutes, note, published_by, published_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: InsertReasonCode :exec
INSERT INTO reason_codes (case_type, reason_code) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: InsertAlertCase :one
INSERT INTO alert_cases (
    id, source, kind, recognised, parsed, severity, policy_version, customer_ref, title,
    fingerprint, slack_channel, slack_ts
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: GetAlertCase :one
SELECT sqlc.embed(a), sqlc.embed(c) FROM alert_cases a JOIN cases c ON c.id = a.id WHERE a.id = $1;

-- name: GetAlertKey :one
SELECT * FROM alert_keys WHERE source = $1 AND source_id = $2;

-- name: InsertAlertKey :exec
INSERT INTO alert_keys (source, source_id, case_id) VALUES ($1, $2, $3);

-- The open case identical alerts join: same fingerprint, not yet closed.
-- name: OpenAlertCaseByFingerprint :one
SELECT a.* FROM alert_cases a JOIN cases c ON c.id = a.id
WHERE a.fingerprint = $1 AND c.status IN ('open', 'triaging')
ORDER BY c.opened_at DESC
LIMIT 1;

-- name: InsertAlertEvent :one
INSERT INTO alert_events (case_id, source, source_id, event, body_hash, body, occurred_at, received_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- The newest event for one source alert: what a resend is compared against.
-- name: LatestAlertEventForKey :one
SELECT * FROM alert_events WHERE source = $1 AND source_id = $2 ORDER BY id DESC LIMIT 1;

-- name: ListAlertEvents :many
SELECT * FROM alert_events WHERE case_id = $1 ORDER BY id;

-- A case's occurrences: how many times its alert was raised, and when first and last.
-- name: AlertOccurrences :one
SELECT count(*)::bigint AS raised,
       coalesce(min(occurred_at), 'epoch'::timestamptz)::timestamptz AS first_seen,
       coalesce(max(received_at), 'epoch'::timestamptz)::timestamptz AS last_seen
FROM alert_events WHERE case_id = $1 AND event = 'raised';

-- Reopen: back to the first status, unowned, as the next opening.
-- name: ReopenCase :exec
UPDATE cases SET status = $2, assignee_id = NULL, status_changed_at = $3, opening = opening + 1
WHERE id = $1;

-- Alert cases for a customer who has since been ingested, waiting to be linked.
-- name: LinkAlertCasesToCustomer :many
UPDATE cases SET customer_id = sqlc.arg(customer_id)
WHERE customer_id IS NULL
  AND id IN (SELECT a.id FROM alert_cases a WHERE a.customer_ref = sqlc.arg(customer_id))
RETURNING id;

-- Open alert cases on a customer, for the risk-alerts check on their withdrawals.
-- name: OpenAlertCasesForCustomer :many
SELECT a.id, a.kind, a.recognised, a.severity, c.status, c.opened_at
FROM alert_cases a JOIN cases c ON c.id = a.id
WHERE c.customer_id = $1 AND c.status IN ('open', 'triaging')
ORDER BY c.opened_at, a.id;

-- The triage queue: every alert case in the given statuses, with its count and last sighting.
-- Sorting by severity and SLA happens in internal/alerts, under the current policy.
-- name: ListAlertCases :many
SELECT sqlc.embed(a), sqlc.embed(c),
       (SELECT count(*) FROM alert_events e WHERE e.case_id = a.id AND e.event = 'raised')::bigint AS raised,
       (SELECT coalesce(max(e.received_at), c.opened_at) FROM alert_events e WHERE e.case_id = a.id)::timestamptz AS last_seen
FROM alert_cases a JOIN cases c ON c.id = a.id
WHERE c.status = ANY(sqlc.arg(statuses)::text[])
ORDER BY c.opened_at, a.id
LIMIT sqlc.arg(max_rows);

-- Volume per kind per day, for the intake page's chart.
-- name: AlertVolumeByKind :many
SELECT a.kind, a.recognised, date_trunc('day', e.received_at)::timestamptz AS day, count(*)::bigint AS raised
FROM alert_events e JOIN alert_cases a ON a.id = e.case_id
WHERE e.event = 'raised' AND e.received_at >= sqlc.arg(since)
GROUP BY a.kind, a.recognised, day
ORDER BY day, a.kind;

-- name: InsertAlertRefusal :exec
INSERT INTO alert_refusals (route, reason, detail, received_at) VALUES ($1, $2, $3, $4);

-- name: AlertRefusalCounts :many
SELECT route, reason, count(*)::bigint AS refused, max(received_at)::timestamptz AS last_at
FROM alert_refusals WHERE received_at >= sqlc.arg(since)
GROUP BY route, reason ORDER BY route, reason;

-- name: InsertSlackOutbox :one
INSERT INTO slack_outbox (case_id, opening, channel, thread_ts, text, created_at, next_attempt_at)
VALUES ($1, $2, $3, $4, $5, $6, $6)
ON CONFLICT (case_id, opening) DO NOTHING
RETURNING *;

-- Due posts, locked so two senders never post the same reply.
-- name: DueSlackPosts :many
SELECT * FROM slack_outbox
WHERE sent_at IS NULL AND next_attempt_at <= $1
ORDER BY next_attempt_at, id
LIMIT $2
FOR UPDATE SKIP LOCKED;

-- name: MarkSlackPostSent :exec
UPDATE slack_outbox SET attempts = attempts + 1, sent_at = $2, last_error = NULL WHERE id = $1;

-- name: MarkSlackPostFailed :exec
UPDATE slack_outbox SET attempts = attempts + 1, next_attempt_at = $2, last_error = $3 WHERE id = $1;

-- name: SlackOutboxHealth :one
SELECT count(*) FILTER (WHERE sent_at IS NULL)::bigint AS pending,
       coalesce(min(created_at) FILTER (WHERE sent_at IS NULL), 'epoch'::timestamptz)::timestamptz AS oldest_pending,
       count(*) FILTER (WHERE sent_at IS NOT NULL)::bigint AS sent,
       coalesce(max(attempts) FILTER (WHERE sent_at IS NULL), 0)::int AS max_attempts,
       coalesce((SELECT o.last_error FROM slack_outbox o WHERE o.sent_at IS NULL AND o.last_error IS NOT NULL
        ORDER BY o.id DESC LIMIT 1), '')::text AS last_error
FROM slack_outbox;

-- name: ListSlackPosts :many
SELECT * FROM slack_outbox WHERE case_id = $1 ORDER BY id;

-- Enrichment: the customers at one normalized address.
-- name: CustomersAtAddress :many
SELECT id FROM customers WHERE address_key = $1 ORDER BY id LIMIT 50;

-- name: CountCustomersAtAddress :one
SELECT count(*)::bigint FROM customers WHERE address_key = $1;

-- name: ListPaymentMethods :many
SELECT * FROM payment_methods WHERE customer_id = $1 ORDER BY id;

-- name: ListDevices :many
SELECT * FROM customer_devices WHERE customer_id = $1 ORDER BY device_id;

-- name: SetCustomerAddress :exec
UPDATE customers SET address = $2, address_key = $3 WHERE id = $1;

-- name: OpenAlertCasesByKind :many
SELECT CASE WHEN NOT a.parsed THEN 'unparsed_alert' WHEN NOT a.recognised THEN 'unrecognised_kind' ELSE a.kind END::text AS reason_code,
       count(*)::int AS open_cases
FROM alert_cases a JOIN cases c ON c.id = a.id
WHERE c.status IN ('open', 'triaging')
GROUP BY 1;
