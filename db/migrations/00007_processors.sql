-- Step 5: payment processors. Each processor's webhooks and reports come in through an adapter
-- (internal/processor). What a processor reports about a deposit is kept here as append-only
-- facts, and turned into cases: chargebacks and declines matched to a customer and deposit,
-- rows that match nothing, status words nobody has mapped yet, and the processor's own gaps
-- (a missing final event, an outage, a report that disagrees with the webhooks).

-- +goose Up

-- A case that came from a processor row may have no customer yet: a chargeback for a deposit we
-- never received, or one grouped case for a status word seen across many customers.
ALTER TABLE cases ALTER COLUMN customer_id DROP NOT NULL;

-- Which processor carries a payout, so its silence can be grouped (an outage), and how a deposit
-- is known to its processor, so a chargeback matches on the processor's own transaction ID.
ALTER TABLE withdrawals ADD COLUMN processor varchar(32) NOT NULL DEFAULT 'generic';
ALTER TABLE deposits ADD COLUMN processor varchar(32);
ALTER TABLE deposits ADD COLUMN processor_transaction_id varchar(128);
-- The withdrawal view gains the processor (a new column goes last, as OR REPLACE requires).
CREATE OR REPLACE VIEW withdrawal_cases AS
SELECT w.id, w.external_reference, w.customer_id, w.payout_method_id, w.amount_cents, w.currency,
       c.status, c.assignee_id AS reviewer_id, w.created_by, w.requested_at,
       w.customer_requested_at, c.status_changed_at, w.processor
FROM withdrawals w
JOIN cases c ON c.id = w.id;

CREATE UNIQUE INDEX deposits_processor_transaction
    ON deposits (processor, processor_transaction_id) WHERE processor_transaction_id IS NOT NULL;

-- Payout callbacks keep going through provider_events, now from any adapter, with the word the
-- processor actually sent.
ALTER TABLE provider_events ADD COLUMN adapter varchar(32) NOT NULL DEFAULT 'generic';
ALTER TABLE provider_events ADD COLUMN raw_status varchar(128);

-- The audit trail gains the processor's moves.
ALTER TABLE audit_events DROP CONSTRAINT audit_events_action_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_action_check CHECK (action IN (
    'received', 'investigated', 'assigned', 'claimed', 'reassigned', 'held', 'released',
    'reinvestigated', 'approved', 'rejected', 'provider_acknowledged', 'provider_confirmed_paid',
    'provider_failed', 'provider_event_refused', 'mismatch_flagged',
    'opened', 'processor_event', 'linked', 'resolved', 'written_off', 'dismissed', 'matched',
    'reversed_by_processor', 'auto_resolved', 'status_map_published'));

ALTER TABLE reconciliation_findings DROP CONSTRAINT reconciliation_findings_kind_check;
ALTER TABLE reconciliation_findings ADD CONSTRAINT reconciliation_findings_kind_check CHECK (kind IN (
    'approved_not_acknowledged', 'submitted_not_confirmed', 'charged_back_after_payout'));

-- The case types a processor opens, as data like the others (migration 00003).
INSERT INTO case_types (case_type, initial_status, requires_recommendation) VALUES
    ('processor_unmatched',      'open', false),
    ('processor_status_unknown', 'open', false),
    ('processor_issue',          'open', false);

-- requires_decision on these types means "a person's resolution": see check_case_status_is_backed.
INSERT INTO case_statuses (case_type, status, needs_assignee, reassignable, decidable, requires_decision) VALUES
    -- The processor itself reverses a chargeback (the operator won the dispute): no person needed.
    ('chargeback', 'reversed_by_processor', false, false, false, NULL),
    ('decline',    'reversed_by_processor', false, false, false, NULL),

    ('processor_unmatched', 'open',         false, false, false, NULL),
    ('processor_unmatched', 'under_review', true,  true,  false, NULL),
    ('processor_unmatched', 'matched',      true,  false, false, 'approve'),
    ('processor_unmatched', 'dismissed',    true,  false, false, 'reject'),

    -- Resolved only by a person publishing a status-map change, which records the resolution.
    ('processor_status_unknown', 'open',     false, false, false, NULL),
    ('processor_status_unknown', 'resolved', false, false, false, 'approve'),

    ('processor_issue', 'open',          false, false, false, NULL),
    ('processor_issue', 'under_review',  true,  true,  false, NULL),
    ('processor_issue', 'resolved',      true,  false, false, 'approve'),
    ('processor_issue', 'dismissed',     true,  false, false, 'reject'),
    -- The missing event arrived, or the processor came back: closed by the event itself.
    ('processor_issue', 'auto_resolved', false, false, false, NULL);

INSERT INTO case_transitions (case_type, from_status, to_status, same_assignee) VALUES
    ('chargeback', 'declined',     'reversed_by_processor', false),
    ('chargeback', 'under_review', 'reversed_by_processor', false),
    ('decline',    'declined',     'reversed_by_processor', false),
    ('decline',    'under_review', 'reversed_by_processor', false),

    ('processor_unmatched', 'open',         'under_review', false),
    ('processor_unmatched', 'under_review', 'matched',      true),
    ('processor_unmatched', 'under_review', 'dismissed',    true),

    ('processor_status_unknown', 'open', 'resolved', false),

    ('processor_issue', 'open',         'under_review',  false),
    ('processor_issue', 'under_review', 'resolved',      true),
    ('processor_issue', 'under_review', 'dismissed',     true),
    ('processor_issue', 'open',         'auto_resolved', false),
    ('processor_issue', 'under_review', 'auto_resolved', false);

INSERT INTO reason_codes (case_type, reason_code) VALUES
    ('withdrawal', 'processor_case_open'),
    ('withdrawal', 'processor_status_unknown');

-- Each adapter's status words, as versions a person publishes. Version 0 is the adapter's
-- built-in list in code; every published version is the whole map, and only ever adds words.
CREATE TABLE processor_status_maps (
    id               bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    adapter          varchar(32)  NOT NULL,
    version          integer      NOT NULL CHECK (version >= 1),
    statuses         jsonb        NOT NULL, -- {"word": "canonical status"}, checked in internal/processor.
    note             text         NOT NULL CHECK (btrim(note) <> '' AND length(note) <= 2000),
    published_by     varchar(64)  NOT NULL REFERENCES users (id),
    published_at     timestamptz  NOT NULL,
    UNIQUE (adapter, version)
);

-- +goose StatementBegin
CREATE FUNCTION check_status_map_publish() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    previous integer;
BEGIN
    IF (SELECT role FROM users WHERE id = NEW.published_by) IS DISTINCT FROM 'ops_admin' THEN
        RAISE EXCEPTION 'only ops can publish a status map' USING ERRCODE = 'restrict_violation';
    END IF;
    SELECT coalesce(max(version), 0) INTO previous FROM processor_status_maps WHERE adapter = NEW.adapter;
    IF NEW.version <> previous + 1 THEN
        RAISE EXCEPTION 'the next % status map is version %, not %', NEW.adapter, previous + 1, NEW.version
            USING ERRCODE = 'unique_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER status_map_publish_is_legitimate BEFORE INSERT ON processor_status_maps
    FOR EACH ROW EXECUTE FUNCTION check_status_map_publish();

-- One uploaded report. The same bytes sent again return this row: nothing is applied twice.
CREATE TABLE processor_reports (
    id          bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    adapter     varchar(32)  NOT NULL,
    body_hash   varchar(64)  NOT NULL,
    filename    varchar(255) NOT NULL,
    rows        integer      NOT NULL,
    summary     jsonb        NOT NULL,
    received_by varchar(64)  NOT NULL REFERENCES users (id),
    received_at timestamptz  NOT NULL,
    UNIQUE (adapter, body_hash)
);

-- One fact a processor reported: this status, for this dispute, return or payment. The same
-- fact from a webhook and from the daily report is one row; each sighting is kept separately.
CREATE TABLE processor_events (
    id               bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    adapter          varchar(32)  NOT NULL,
    fact_key         varchar(300) NOT NULL,
    item_ref         varchar(128) NOT NULL,  -- The processor's ID for what happened.
    transaction_id   varchar(128),           -- The processor's ID for the payment.
    reference        varchar(128),           -- Our ID, as we gave it to the processor.
    raw_status       varchar(128) NOT NULL,  -- The word exactly as sent.
    meaning          varchar(32),            -- What the word means under the status map; null if unknown.
    amount_cents     bigint,
    reason_code      varchar(64),
    occurred_at      timestamptz  NOT NULL,
    customer_id      varchar(64)  REFERENCES customers (id),
    deposit_id       varchar(64)  REFERENCES deposits (id),
    withdrawal_id    uuid         REFERENCES withdrawals (id),
    outcome          varchar(32)  NOT NULL CHECK (outcome IN (
        'applied', 'no_change', 'unknown_status', 'unmatched', 'refused_out_of_order')),
    -- A status-map change re-applies an unknown event as a new row that names the original.
    remaps_event_id  bigint       REFERENCES processor_events (id),
    status_map_version integer    NOT NULL,
    item_hash        varchar(64)  NOT NULL,
    recorded_at      timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (adapter, fact_key),
    -- An unknown word has no meaning, and only an unknown word (or a row we couldn't match) lacks one.
    CONSTRAINT meaning_is_known CHECK (
        (outcome <> 'unknown_status' OR meaning IS NULL)
        AND (meaning IS NOT NULL OR outcome IN ('unknown_status', 'unmatched')))
);
CREATE INDEX processor_events_deposit ON processor_events (deposit_id, id);
CREATE INDEX processor_events_customer ON processor_events (customer_id, id);
CREATE INDEX processor_events_unknown ON processor_events (adapter, raw_status) WHERE outcome = 'unknown_status';

-- Where and when a fact was seen: a webhook (with the processor's event ID) or a report row.
CREATE TABLE processor_sightings (
    id         bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    event_id   bigint       NOT NULL REFERENCES processor_events (id),
    adapter    varchar(32)  NOT NULL,
    source     varchar(16)  NOT NULL CHECK (source IN ('webhook', 'report', 'remap')),
    webhook_event_id varchar(128),
    -- Deferred: a report's rows are processed before the report row, which carries their summary.
    report_id  bigint       REFERENCES processor_reports (id) DEFERRABLE INITIALLY DEFERRED,
    report_row integer,
    seen_at    timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT webhook_names_its_event CHECK ((source = 'webhook') = (webhook_event_id IS NOT NULL)),
    CONSTRAINT report_names_its_row CHECK ((source = 'report') = (report_id IS NOT NULL AND report_row IS NOT NULL))
);
-- A webhook retried with the same event ID is one sighting.
CREATE UNIQUE INDEX processor_sightings_webhook ON processor_sightings (adapter, webhook_event_id)
    WHERE webhook_event_id IS NOT NULL;
CREATE INDEX processor_sightings_event ON processor_sightings (event_id);

-- What a processor case is about. One row per case, never changed; the case's status lives on cases.
CREATE TABLE processor_cases (
    id                    uuid         PRIMARY KEY REFERENCES cases (id),
    adapter               varchar(32)  NOT NULL,
    kind                  varchar(32)  NOT NULL CHECK (kind IN (
        'chargeback', 'decline', 'unmatched', 'status_unknown', 'missing_event', 'outage',
        'discrepancy', 'tracker_only', 'charged_back_after_payout', 'unreadable_row')),
    -- What makes it this case and no other, within its adapter and kind: a dispute ID, a word, a
    -- withdrawal ID. A second sighting of the same thing finds this case instead of opening one.
    item_ref              varchar(300) NOT NULL,
    deposit_id            varchar(64)  REFERENCES deposits (id),
    withdrawal_id         uuid         REFERENCES withdrawals (id),
    amount_cents          bigint,
    deposit_amount_cents  bigint,
    processor_reason_code varchar(64),
    raw_status            varchar(128),
    matched_by            varchar(16)  CHECK (matched_by IN ('transaction_id', 'reference', 'person')),
    urgent                boolean      NOT NULL DEFAULT false,
    details               jsonb        NOT NULL,
    opened_by_event       bigint       REFERENCES processor_events (id),
    UNIQUE (adapter, kind, item_ref)
);
CREATE INDEX processor_cases_deposit ON processor_cases (deposit_id);

-- A case that explains another: the grouped status case and each withdrawal it blocks, an outage
-- and each payout it silenced.
CREATE TABLE case_links (
    case_id        uuid        NOT NULL REFERENCES cases (id),
    linked_case_id uuid        NOT NULL REFERENCES cases (id),
    reason         varchar(32) NOT NULL CHECK (reason IN ('blocked_by_status', 'silenced_by_outage', 'opened_from')),
    linked_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (case_id, linked_case_id)
);

-- How a non-withdrawal case was closed, and by whom: the person who adjusted it.
CREATE TABLE case_resolutions (
    id                     bigint      GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    case_id                uuid        NOT NULL UNIQUE REFERENCES cases (id),
    outcome                varchar(32) NOT NULL,
    reason_code            varchar(64),
    amount_recovered_cents bigint      CHECK (amount_recovered_cents >= 0),
    deposit_id             varchar(64) REFERENCES deposits (id), -- For "matched": the deposit chosen.
    note                   text        NOT NULL CHECK (btrim(note) <> '' AND length(note) <= 2000),
    resolved_by            varchar(64) NOT NULL REFERENCES users (id),
    resolved_at            timestamptz NOT NULL
);

-- A cascade (re-running a customer's open withdrawals) runs once per triggering event.
CREATE TABLE cascades (
    trigger_key  varchar(300) PRIMARY KEY,
    customer_id  varchar(64)  NOT NULL REFERENCES customers (id),
    rerun        integer      NOT NULL,
    ran_at       timestamptz  NOT NULL
);

-- A non-withdrawal case in a status that needs a person's resolution must have one, by a person,
-- for that status. Withdrawals keep their decision rule unchanged.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION check_case_status_is_backed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    needed      varchar(16);
    by_decision boolean;
BEGIN
    SELECT requires_decision INTO needed FROM case_statuses
    WHERE case_type = NEW.case_type AND status = NEW.status;
    SELECT requires_recommendation INTO by_decision FROM case_types WHERE case_type = NEW.case_type;
    IF needed IS NOT NULL AND by_decision AND NOT EXISTS (
        SELECT 1 FROM decisions d LEFT JOIN users u ON u.id = d.decided_by
        WHERE d.case_id = NEW.id AND d.outcome = needed
          AND (u.role = 'reviewer' OR d.approved_under_policy IS NOT NULL)
    ) THEN
        RAISE EXCEPTION 'case % is % without a reviewer''s decision', NEW.id, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF needed IS NOT NULL AND NOT by_decision AND NOT EXISTS (
        SELECT 1 FROM case_resolutions r JOIN users u ON u.id = r.resolved_by
        WHERE r.case_id = NEW.id AND r.outcome = NEW.status AND u.role IN ('reviewer', 'ops_admin')
    ) THEN
        RAISE EXCEPTION 'case % is % without a person''s resolution', NEW.id, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.status <> (SELECT initial_status FROM case_types WHERE case_type = NEW.case_type)
       AND by_decision
       AND NOT EXISTS (SELECT 1 FROM recommendations WHERE case_id = NEW.id) THEN
        RAISE EXCEPTION 'case % left its first status without a recommendation', NEW.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER processor_status_maps_append_only BEFORE UPDATE OR DELETE ON processor_status_maps
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_reports_append_only BEFORE UPDATE OR DELETE ON processor_reports
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_events_append_only BEFORE UPDATE OR DELETE ON processor_events
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_sightings_append_only BEFORE UPDATE OR DELETE ON processor_sightings
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_cases_append_only BEFORE UPDATE OR DELETE ON processor_cases
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER case_links_append_only BEFORE UPDATE OR DELETE ON case_links
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER case_resolutions_append_only BEFORE UPDATE OR DELETE ON case_resolutions
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER cascades_append_only BEFORE UPDATE OR DELETE ON cascades
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_tables_no_truncate BEFORE TRUNCATE ON processor_events
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_sightings_no_truncate BEFORE TRUNCATE ON processor_sightings
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER processor_cases_no_truncate BEFORE TRUNCATE ON processor_cases
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER case_resolutions_no_truncate BEFORE TRUNCATE ON case_resolutions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();

GRANT INSERT ON processor_status_maps, processor_reports, processor_events, processor_sightings,
    processor_cases, case_links, case_resolutions, cascades TO payout_review_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'processor facts and cases are audit history; this migration is never reversed';
END $$;
-- +goose StatementEnd
