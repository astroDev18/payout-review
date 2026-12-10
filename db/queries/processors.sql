-- Payment processors (migration 00007): status maps, the facts they report, and the cases opened
-- from them. Every table here is append-only; a case's status lives on cases.

-- name: LatestStatusMap :one
SELECT * FROM processor_status_maps WHERE adapter = $1 ORDER BY version DESC LIMIT 1;

-- name: ListStatusMaps :many
SELECT * FROM processor_status_maps WHERE adapter = $1 ORDER BY version DESC;

-- name: InsertStatusMap :one
INSERT INTO processor_status_maps (adapter, version, statuses, note, published_by, published_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- One fact, once: the same status for the same dispute or payment from a webhook and from a
-- report is one row. Returns nothing when the fact is already on file.
-- name: InsertProcessorEvent :one
INSERT INTO processor_events (
    adapter, fact_key, item_ref, transaction_id, reference, raw_status, meaning, amount_cents,
    reason_code, occurred_at, customer_id, deposit_id, outcome, remaps_event_id,
    status_map_version, item_hash
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
ON CONFLICT (adapter, fact_key) DO NOTHING
RETURNING *;

-- name: GetProcessorEvent :one
SELECT * FROM processor_events WHERE id = $1;

-- name: GetProcessorEventByFact :one
SELECT * FROM processor_events WHERE adapter = $1 AND fact_key = $2;

-- Returns nothing for a webhook event ID already seen from this adapter (a retry).
-- name: InsertSighting :one
INSERT INTO processor_sightings (event_id, adapter, source, webhook_event_id, report_id, report_row)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (adapter, webhook_event_id) WHERE webhook_event_id IS NOT NULL DO NOTHING
RETURNING *;

-- name: GetWebhookSighting :one
SELECT * FROM processor_sightings WHERE adapter = $1 AND webhook_event_id = $2;

-- name: ListSightings :many
SELECT * FROM processor_sightings WHERE event_id = $1 ORDER BY id;

-- The state a processor last applied to a deposit: what a new status moves from.
-- name: LatestAppliedDepositEvent :one
SELECT * FROM processor_events
WHERE deposit_id = $1 AND outcome = 'applied'
ORDER BY id DESC
LIMIT 1;

-- The last word each processor sent about each of a customer's deposits, applied or not yet
-- understood: what the checks read on top of the operator's own deposit status.
-- name: ProcessorDepositStates :many
SELECT DISTINCT ON (deposit_id) *
FROM processor_events
WHERE customer_id = $1 AND deposit_id IS NOT NULL AND outcome IN ('applied', 'unknown_status')
ORDER BY deposit_id, id DESC;

-- Unknown-status facts not yet re-applied under a later status map.
-- name: UnremappedUnknownEvents :many
SELECT e.* FROM processor_events e
WHERE e.adapter = $1 AND lower(e.raw_status) = lower(sqlc.arg(raw_status)::varchar) AND e.outcome = 'unknown_status'
  AND NOT EXISTS (SELECT 1 FROM processor_events r WHERE r.remaps_event_id = e.id)
ORDER BY e.id;

-- name: ListDepositEvents :many
SELECT * FROM processor_events WHERE deposit_id = $1 ORDER BY id;

-- name: GetDepositForProcessor :one
SELECT * FROM deposits WHERE id = $1;

-- name: DepositByTransaction :one
SELECT * FROM deposits WHERE processor = $1 AND processor_transaction_id = $2;

-- Deposits that could be the one a row describes when it carries no ID we know: same amount, same
-- day. Never linked automatically; a person picks one.
-- name: DepositCandidates :many
SELECT * FROM deposits
WHERE amount_cents = $1 AND created_at >= sqlc.arg(day_start)::timestamptz AND created_at < sqlc.arg(day_end)::timestamptz
ORDER BY created_at, id
LIMIT 10;

-- name: InsertCase :exec
INSERT INTO cases (id, case_type, customer_id, status, created_by, opened_at, status_changed_at)
VALUES ($1, $2, $3, $4, $5, $6, $6);

-- name: InsertProcessorCase :one
INSERT INTO processor_cases (
    id, adapter, kind, item_ref, deposit_id, withdrawal_id, amount_cents, deposit_amount_cents,
    processor_reason_code, raw_status, matched_by, urgent, details, opened_by_event
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (adapter, kind, item_ref) DO NOTHING
RETURNING *;

-- name: GetProcessorCase :one
SELECT * FROM processor_cases WHERE id = $1;

-- name: FindProcessorCase :one
SELECT * FROM processor_cases WHERE adapter = $1 AND kind = $2 AND item_ref = $3;

-- Chargeback and decline cases on a deposit that a processor reversal can still close.
-- name: OpenDisputeCasesForDeposit :many
SELECT sqlc.embed(p), c.status AS case_status FROM processor_cases p
JOIN cases c ON c.id = p.id
WHERE p.deposit_id = $1 AND p.kind IN ('chargeback', 'decline') AND c.status IN ('declined', 'under_review')
ORDER BY c.opened_at;

-- Chargeback and decline cases still open for a customer: each one stops their payouts.
-- name: OpenDisputeCasesForCustomer :many
SELECT sqlc.embed(p), c.status AS case_status, c.opened_at FROM processor_cases p
JOIN cases c ON c.id = p.id
WHERE c.customer_id = $1 AND p.kind IN ('chargeback', 'decline') AND c.status IN ('declined', 'under_review')
ORDER BY c.opened_at, p.id;

-- An open case of a kind, for one thing: the missing event for a withdrawal, the outage for an adapter.
-- name: OpenProcessorCasesOfKind :many
SELECT sqlc.embed(p), c.status AS case_status FROM processor_cases p
JOIN cases c ON c.id = p.id
WHERE p.adapter = $1 AND p.kind = $2 AND c.status IN ('open', 'under_review')
ORDER BY c.opened_at, p.id;

-- name: OpenMissingEventCases :many
SELECT sqlc.embed(p), c.status AS case_status FROM processor_cases p
JOIN cases c ON c.id = p.id
WHERE p.kind = 'missing_event' AND p.item_ref LIKE sqlc.arg(prefix)::varchar || '%' AND c.status IN ('open', 'under_review')
ORDER BY p.item_ref;

-- Serializes work on one key (a fact, a deposit, a case identity) until the transaction ends.
-- name: LockKey :exec
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(key)::text, 0));

-- name: InsertCaseLink :exec
INSERT INTO case_links (case_id, linked_case_id, reason) VALUES ($1, $2, $3)
ON CONFLICT (case_id, linked_case_id) DO NOTHING;

-- name: ListCaseLinks :many
SELECT l.*, c.case_type, c.status, c.customer_id FROM case_links l
JOIN cases c ON c.id = CASE WHEN l.case_id = sqlc.arg(id)::uuid THEN l.linked_case_id ELSE l.case_id END
WHERE l.case_id = sqlc.arg(id)::uuid OR l.linked_case_id = sqlc.arg(id)::uuid
ORDER BY l.linked_at, c.id;

-- name: LinkedCaseIDs :many
SELECT linked_case_id FROM case_links WHERE case_id = $1 ORDER BY linked_at, linked_case_id;

-- name: InsertCaseResolution :one
INSERT INTO case_resolutions (
    case_id, outcome, reason_code, amount_recovered_cents, deposit_id, note, resolved_by, resolved_at, opening
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- The resolution of the case's latest opening.
-- name: GetCaseResolution :one
SELECT * FROM case_resolutions WHERE case_id = $1 ORDER BY opening DESC LIMIT 1;

-- Returns nothing when this event has already run its cascade.
-- name: InsertCascade :one
INSERT INTO cascades (trigger_key, customer_id, rerun, ran_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (trigger_key) DO NOTHING
RETURNING *;

-- name: CountCascades :one
SELECT count(*) FROM cascades WHERE trigger_key LIKE sqlc.arg(prefix)::varchar || '%';

-- A customer's withdrawals still waiting on a person: the ones a new processor fact re-checks.
-- Locks the customer's open withdrawal cases (the view itself can't be locked by the app login),
-- so a re-run and a reviewer's decision on the same case take turns.
-- name: LockOpenWithdrawalsForCustomer :exec
SELECT id FROM cases
WHERE customer_id = $1 AND case_type = 'withdrawal' AND status IN ('received', 'queued', 'claimed', 'on_hold')
ORDER BY id
FOR UPDATE;

-- name: OpenWithdrawalsForCustomer :many
SELECT * FROM withdrawal_cases
WHERE customer_id = $1 AND status IN ('received', 'queued', 'claimed', 'on_hold')
ORDER BY requested_at, id;

-- Withdrawals already decided and on their way out, asked for after a deposit was made: a
-- chargeback on that deposit arrived too late to stop them.
-- name: DecidedWithdrawalsSince :many
SELECT * FROM withdrawal_cases
WHERE customer_id = $1 AND status IN ('approved', 'submitted', 'paid') AND requested_at >= $2
ORDER BY requested_at, id;

-- name: NextProcessorReportID :one
SELECT nextval(pg_get_serial_sequence('processor_reports', 'id'))::bigint;

-- name: InsertProcessorReport :one
INSERT INTO processor_reports (id, adapter, body_hash, filename, rows, summary, received_by, received_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetProcessorReportByHash :one
SELECT * FROM processor_reports WHERE adapter = $1 AND body_hash = $2;

-- Facts a webhook brought, dated within a report's span: what the report should also list.
-- name: WebhookFactsBetween :many
SELECT DISTINCT e.id, e.fact_key, e.item_ref, e.raw_status FROM processor_events e
JOIN processor_sightings s ON s.event_id = e.id AND s.source = 'webhook'
WHERE e.adapter = $1 AND e.occurred_at >= sqlc.arg(from_at)::timestamptz AND e.occurred_at <= sqlc.arg(to_at)::timestamptz
  AND e.remaps_event_id IS NULL
ORDER BY e.id;

-- name: HasWebhookSighting :one
SELECT EXISTS (SELECT 1 FROM processor_sightings WHERE event_id = $1 AND source = 'webhook');

-- The last time anything arrived from an adapter, by webhook or report, for deposits or payouts.
-- name: LastHeardFrom :one
-- The epoch when nothing has ever arrived.
SELECT COALESCE(GREATEST(
    (SELECT max(seen_at) FROM processor_sightings WHERE adapter = sqlc.arg(adapter)::varchar AND source <> 'remap'),
    (SELECT max(received_at) FROM provider_events WHERE adapter = sqlc.arg(adapter)::varchar)
), 'epoch'::timestamptz)::timestamptz AS last_heard;

-- name: AdapterSendsWebhooks :one
SELECT EXISTS (SELECT 1 FROM processor_sightings WHERE adapter = $1 AND source = 'webhook');

-- Payouts the processor has gone quiet on, per adapter (the same windows as reconcile).
-- name: StuckPayouts :many
SELECT * FROM withdrawal_cases w
WHERE (w.status = 'approved' AND w.status_changed_at < sqlc.arg(approved_before)::timestamptz)
   OR (w.status = 'submitted' AND w.status_changed_at < sqlc.arg(submitted_before)::timestamptz)
ORDER BY w.status_changed_at, w.id;

-- Deposits whose processor last said pending, longer ago than the settle window.
-- name: StuckDeposits :many
SELECT e.* FROM processor_events e
WHERE e.deposit_id IS NOT NULL AND e.outcome = 'applied' AND e.meaning = 'deposit_pending' AND e.occurred_at < $1
  AND NOT EXISTS (
      SELECT 1 FROM processor_events later
      WHERE later.deposit_id = e.deposit_id AND later.outcome = 'applied' AND later.id > e.id)
ORDER BY e.id;

-- The grouped evidence for one unknown status word, every number from these rows.
-- name: UnknownStatusEvidence :one
-- The epoch for both times when there are no events (events = 0).
SELECT COALESCE(min(e.recorded_at), 'epoch')::timestamptz AS first_seen,
       COALESCE(max(e.recorded_at), 'epoch')::timestamptz AS last_seen,
       count(*)                       AS events,
       count(DISTINCT e.deposit_id)   AS deposits,
       count(DISTINCT e.customer_id)  AS customers,
       COALESCE(sum(d.amount_cents), 0)::bigint AS dollars_cents
FROM processor_events e
LEFT JOIN deposits d ON d.id = e.deposit_id
WHERE e.adapter = $1 AND lower(e.raw_status) = lower(sqlc.arg(raw_status)::varchar) AND e.outcome = 'unknown_status';

-- For each deposit carrying the word: the state before it, and when that was set.
-- name: UnknownStatusDeposits :many
SELECT e.id AS event_id, e.deposit_id, e.customer_id, d.amount_cents, e.recorded_at,
       prev.meaning AS previous_state,
       -- The epoch when there was no earlier state; previous_state is null then.
       COALESCE(prev.occurred_at, 'epoch'::timestamptz)::timestamptz AS previous_since, d.status AS operator_status
FROM processor_events e
JOIN deposits d ON d.id = e.deposit_id
LEFT JOIN LATERAL (
    SELECT p.meaning, p.occurred_at FROM processor_events p
    WHERE p.deposit_id = e.deposit_id AND p.outcome = 'applied' AND p.id < e.id
    ORDER BY p.id DESC LIMIT 1
) prev ON true
WHERE e.adapter = $1 AND lower(e.raw_status) = lower(sqlc.arg(raw_status)::varchar) AND e.outcome = 'unknown_status'
ORDER BY e.id
LIMIT 200;

-- Payout callbacks carrying an unknown word from this adapter.
-- name: UnknownPayoutEvents :many
SELECT * FROM provider_events
WHERE adapter = $1 AND lower(raw_status) = lower(sqlc.arg(raw_status)::varchar) AND outcome = 'refused_unknown_status'
ORDER BY id;

-- name: BlockedOpenWithdrawals :one
SELECT count(*) FROM case_links l
JOIN cases c ON c.id = l.linked_case_id
WHERE l.case_id = $1 AND l.reason = 'blocked_by_status' AND c.status IN ('received', 'queued', 'claimed', 'on_hold');

-- name: ListCaseAudit :many
SELECT * FROM audit_events WHERE case_id = $1 ORDER BY id;

-- name: CustomerExists :one
SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1);

-- The processor's latest applied state of each of a customer's deposits. The checks read it on
-- top of the operator's own status, so a later ingest can't paper over a chargeback.
-- name: ProcessorDepositOverlay :many
SELECT DISTINCT ON (deposit_id) deposit_id, meaning, adapter, id
FROM processor_events
WHERE customer_id = $1 AND deposit_id IS NOT NULL AND outcome = 'applied'
ORDER BY deposit_id, id DESC;

-- A customer's facts carrying a word nobody has mapped yet: each blocks their payouts until the
-- grouped case for the word is resolved by publishing a mapping.
-- name: OpenUnknownStatusFactsForCustomer :many
SELECT e.id AS fact_id, e.adapter, e.raw_status, e.deposit_id, p.id AS case_id
FROM processor_events e
JOIN processor_cases p ON p.adapter = e.adapter AND p.kind = 'status_unknown' AND p.item_ref = lower(btrim(e.raw_status))
JOIN cases c ON c.id = p.id
WHERE e.customer_id = $1 AND e.outcome = 'unknown_status' AND c.status = 'open'
ORDER BY e.id;
