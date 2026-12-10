-- The integrations page: when each partner last reached us, how much in the last day, and what is
-- waiting to go out to the partners we call. 'epoch' stands for "never".

-- name: InboundActivity :one
SELECT
    (SELECT coalesce(max(i.received_at), 'epoch') FROM ingest_events i)::timestamptz AS snapshots_last_at,
    (SELECT count(*) FROM ingest_events i WHERE i.received_at >= sqlc.arg(since)::timestamptz)::bigint AS snapshots_day,
    (SELECT coalesce(max(w.requested_at), 'epoch') FROM withdrawals w)::timestamptz AS withdrawals_last_at,
    (SELECT count(*) FROM withdrawals w WHERE w.requested_at >= sqlc.arg(since)::timestamptz)::bigint AS withdrawals_day,
    (SELECT coalesce(max(p.received_at), 'epoch') FROM provider_events p)::timestamptz AS provider_last_at,
    (SELECT count(*) FROM provider_events p WHERE p.received_at >= sqlc.arg(since)::timestamptz)::bigint AS provider_day;

-- name: ProcessorActivity :many
SELECT e.adapter,
       max(e.recorded_at)::timestamptz AS last_at,
       count(*) FILTER (WHERE e.recorded_at >= sqlc.arg(since)::timestamptz)::bigint AS events_day,
       count(*) FILTER (WHERE e.recorded_at >= sqlc.arg(since)::timestamptz AND e.outcome = 'unknown_status')::bigint AS unknown_day
FROM processor_events e
WHERE e.recorded_at >= sqlc.arg(since)::timestamptz - interval '30 days'
GROUP BY e.adapter
ORDER BY e.adapter;

-- name: AlertSourceActivity :many
SELECT e.source,
       max(e.received_at)::timestamptz AS last_at,
       count(*) FILTER (WHERE e.received_at >= sqlc.arg(since)::timestamptz)::bigint AS events_day
FROM alert_events e
WHERE e.received_at >= sqlc.arg(since)::timestamptz - interval '30 days'
GROUP BY e.source
ORDER BY e.source;

-- name: RefusedIntake :many
SELECT r.route, count(*)::bigint AS refused, max(r.received_at)::timestamptz AS last_at
FROM alert_refusals r WHERE r.received_at >= sqlc.arg(since)::timestamptz
GROUP BY r.route ORDER BY r.route;

-- name: OutboundBacklog :one
SELECT
    (SELECT count(*) FROM write_backs b WHERE b.state = 'pending')::bigint AS write_backs_pending,
    (SELECT count(*) FROM write_backs b WHERE b.state = 'pending' AND b.attempts > 0)::bigint AS write_backs_retrying,
    (SELECT count(*) FROM write_backs b WHERE b.state = 'awaiting_person')::bigint AS write_backs_awaiting_person,
    (SELECT count(*) FROM write_backs b WHERE b.state = 'failed' AND b.created_at >= sqlc.arg(since)::timestamptz)::bigint AS write_backs_failed_day,
    (SELECT coalesce(max(b.applied_at), 'epoch') FROM write_backs b)::timestamptz AS write_backs_last_applied_at,
    (SELECT count(*) FROM document_requests r JOIN cases c ON c.id = r.id
        WHERE r.vendor_request_id IS NULL AND c.status = 'requested')::bigint AS vendor_waiting,
    (SELECT count(*) FROM document_requests r JOIN cases c ON c.id = r.id
        WHERE r.vendor_state = 'unreachable' AND c.status = 'requested')::bigint AS vendor_unreachable,
    (SELECT count(*) FROM slack_outbox s WHERE s.sent_at IS NULL)::bigint AS slack_unsent,
    (SELECT count(*) FROM slack_outbox s WHERE s.sent_at IS NULL AND s.attempts > 0)::bigint AS slack_retrying,
    (SELECT coalesce(max(s.sent_at), 'epoch') FROM slack_outbox s)::timestamptz AS slack_last_sent_at;
