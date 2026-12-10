-- Step 7: account actions. Any case can propose an action on the customer's account (restrict,
-- unrestrict, add a flag, add a note, or reject their pending withdrawals) with its evidence
-- copied at proposal time. A person allowed to approve that kind of action approves it; only
-- then is it written back to the operator's admin system, by a worker, after the approval has
-- committed. We never act on an account on our own.

-- +goose Up

-- The system actor that proposes actions from processor events (a decline or chargeback).
INSERT INTO users (id, role) VALUES ('account-actions', 'system');

-- Who may approve what, as data. "Named approver" kinds can only be approved by a person in
-- the listed roles, never by an automated reviewer or a policy, at any autonomy level.
CREATE TABLE account_action_rules (
    category                varchar(32) PRIMARY KEY CHECK (category IN ('standard', 'responsible_gaming', 'sar', 'withdrawals')),
    approver_roles          text[]      NOT NULL,
    named_approver_required boolean     NOT NULL
);
INSERT INTO account_action_rules (category, approver_roles, named_approver_required) VALUES
    ('standard',           '{reviewer,ops_admin}',  false),
    ('responsible_gaming', '{finance_compliance}',  true),
    ('sar',                '{finance_compliance}',  true),
    -- Rejecting withdrawals records a reviewer's decision on each one, so a reviewer approves.
    ('withdrawals',        '{reviewer}',            true);

-- The account_action type exists since migration 00003. A person can also close one that is
-- no longer wanted, and a "write-back failed" case for ops is new.
INSERT INTO case_statuses (case_type, status, needs_assignee, reassignable, decidable, requires_decision) VALUES
    ('account_action', 'withdrawn', true, false, false, 'reject');
INSERT INTO case_transitions (case_type, from_status, to_status, same_assignee) VALUES
    ('account_action', 'claimed', 'withdrawn', true);

INSERT INTO case_types (case_type, initial_status, requires_recommendation) VALUES
    ('write_back_failed', 'open', false);
INSERT INTO case_statuses (case_type, status, needs_assignee, reassignable, decidable, requires_decision) VALUES
    ('write_back_failed', 'open',      false, false, false, NULL),
    ('write_back_failed', 'triaging',  true,  true,  true,  NULL),
    ('write_back_failed', 'resolved',  true,  false, false, 'approve'),
    ('write_back_failed', 'dismissed', true,  false, false, 'reject');
INSERT INTO case_transitions (case_type, from_status, to_status, same_assignee) VALUES
    ('write_back_failed', 'open',     'triaging',  false),
    ('write_back_failed', 'triaging', 'resolved',  true),
    ('write_back_failed', 'triaging', 'dismissed', true);

INSERT INTO reason_codes (case_type, reason_code) VALUES
    ('write_back_failed', 'retries_exhausted'),
    ('write_back_failed', 'customer_closed'),
    ('write_back_failed', 'adapter_refused');

ALTER TABLE case_links DROP CONSTRAINT case_links_reason_check;
ALTER TABLE case_links ADD CONSTRAINT case_links_reason_check CHECK (reason IN (
    'blocked_by_status', 'silenced_by_outage', 'opened_from', 'proposed_from', 'conflicts_with', 'write_back_of'));

ALTER TABLE audit_events DROP CONSTRAINT audit_events_action_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_action_check CHECK (action IN (
    'received', 'investigated', 'assigned', 'claimed', 'reassigned', 'held', 'released',
    'reinvestigated', 'approved', 'rejected', 'provider_acknowledged', 'provider_confirmed_paid',
    'provider_failed', 'provider_event_refused', 'mismatch_flagged',
    'opened', 'processor_event', 'linked', 'resolved', 'written_off', 'dismissed', 'matched',
    'reversed_by_processor', 'auto_resolved', 'status_map_published',
    'alert_updated', 'alert_edited', 'alert_deleted', 'reopened', 'actioned', 'customer_linked',
    'alert_policy_published',
    'action_proposed', 'action_refused', 'action_approved', 'action_rejected', 'action_withdrawn',
    'write_back_attempted', 'write_back_applied', 'write_back_failed', 'write_back_confirmed_manually',
    'account_mismatch_found'));

-- An account action: what is proposed, on whom, from which case, and the evidence as it stood.
CREATE TABLE account_actions (
    id              uuid         PRIMARY KEY REFERENCES cases (id),
    action          varchar(32)  NOT NULL CHECK (action IN ('restrict', 'unrestrict', 'add_flag', 'add_note', 'reject_withdrawals')),
    flag            varchar(64),
    note            text         CHECK (note IS NULL OR length(note) <= 2000),
    category        varchar(32)  NOT NULL REFERENCES account_action_rules (category),
    customer_id     varchar(64)  NOT NULL REFERENCES customers (id),
    proposed_from   uuid         REFERENCES cases (id),
    proposed_by     varchar(64)  NOT NULL REFERENCES users (id),
    proposed_at     timestamptz  NOT NULL,
    reason          text         NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 2000),
    evidence        jsonb        NOT NULL,
    evidence_hash   varchar(64)  NOT NULL,
    -- For reject_withdrawals: the withdrawals the proposal covers.
    withdrawal_ids  uuid[]       NOT NULL DEFAULT '{}',
    CONSTRAINT flag_matches_action CHECK ((action = 'add_flag') = (flag IS NOT NULL)),
    CONSTRAINT note_matches_action CHECK (action <> 'add_note' OR btrim(coalesce(note, '')) <> ''),
    CONSTRAINT withdrawals_match_action CHECK ((action = 'reject_withdrawals') = (cardinality(withdrawal_ids) > 0))
);
CREATE INDEX account_actions_customer ON account_actions (customer_id);

-- The write-back of one approved action: an outbox row the approval inserts in its own
-- transaction, and a worker sends after it commits. The idempotency key goes to the operator's
-- API, so a retry never applies a change twice.
CREATE TABLE write_backs (
    action_id        uuid         PRIMARY KEY REFERENCES account_actions (id),
    idempotency_key  uuid         NOT NULL UNIQUE,
    mode             varchar(16)  NOT NULL CHECK (mode IN ('api', 'manual')),
    state            varchar(32)  NOT NULL CHECK (state IN (
        'pending', 'applied', 'already_in_state', 'customer_closed', 'failed', 'awaiting_person')),
    attempts         integer      NOT NULL DEFAULT 0,
    next_attempt_at  timestamptz  NOT NULL,
    leased_until     timestamptz,
    last_error       text,
    response         jsonb,
    applied_at       timestamptz,
    confirmed_by     varchar(64)  REFERENCES users (id), -- Manual mode: who applied it in the admin.
    failed_case_id   uuid         REFERENCES cases (id),
    created_at       timestamptz  NOT NULL,
    -- Applied means the operator's system confirmed it, or a named person did in manual mode.
    CONSTRAINT applied_is_confirmed CHECK (
        state NOT IN ('applied', 'already_in_state') OR (applied_at IS NOT NULL AND (response IS NOT NULL OR confirmed_by IS NOT NULL)))
);
CREATE INDEX write_backs_due ON write_backs (next_attempt_at) WHERE state = 'pending';

-- Reconcile's findings on accounts: what we approved against what the operator's system shows.
CREATE TABLE account_findings (
    id           bigint       GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    customer_id  varchar(64)  NOT NULL REFERENCES customers (id),
    action_id    uuid         REFERENCES account_actions (id),
    field        varchar(64)  NOT NULL, -- restricted, flag:<name>
    expected     text         NOT NULL,
    actual       text         NOT NULL,
    message      text         NOT NULL,
    detected_at  timestamptz  NOT NULL,
    UNIQUE (customer_id, field, expected, actual)
);

-- The demo's simulated operator admin. Not our data: it stands in for the
-- operator's system, so it lives in its own tables and is the only thing the simulator touches.
CREATE TABLE sim_admin_accounts (
    customer_id  varchar(64)  PRIMARY KEY,
    status       varchar(16)  NOT NULL CHECK (status IN ('active', 'restricted', 'closed')),
    flags        text[]       NOT NULL DEFAULT '{}',
    notes        jsonb        NOT NULL DEFAULT '[]',
    updated_at   timestamptz  NOT NULL
);
CREATE TABLE sim_admin_requests (
    idempotency_key  uuid         PRIMARY KEY,
    customer_id      varchar(64)  NOT NULL,
    request          jsonb        NOT NULL,
    response         jsonb        NOT NULL,
    received_at      timestamptz  NOT NULL
);

-- Guards.

-- An account action is approved only by a person whose role its category allows, who did not
-- propose it. The automated reviewer and system actors are never among the allowed roles, so
-- no autonomy setting can clear one.
-- +goose StatementBegin
CREATE FUNCTION check_account_action_approval() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    approver varchar(64);
    allowed  boolean;
BEGIN
    IF NEW.case_type <> 'account_action' OR NEW.status NOT IN ('approved', 'applied') THEN
        RETURN NULL;
    END IF;
    SELECT r.resolved_by, u.role = ANY (rules.approver_roles) AND r.resolved_by <> a.proposed_by
    INTO approver, allowed
    FROM case_resolutions r
    JOIN users u ON u.id = r.resolved_by
    JOIN account_actions a ON a.id = r.case_id
    JOIN account_action_rules rules ON rules.category = a.category
    WHERE r.case_id = NEW.id AND r.opening = NEW.opening AND r.outcome = 'approved';
    IF approver IS NULL OR NOT allowed THEN
        RAISE EXCEPTION 'account action % is % without approval by an allowed person', NEW.id, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER account_action_approval AFTER INSERT OR UPDATE OF status ON cases
    DEFERRABLE INITIALLY IMMEDIATE
    FOR EACH ROW EXECUTE FUNCTION check_account_action_approval();

-- "approved" in check_case_status_is_backed means a resolution with outcome = status, and an
-- applied action is backed by its approval: allow 'approved' to back 'applied'.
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
        WHERE r.case_id = NEW.id AND r.opening = NEW.opening
          AND (r.outcome = NEW.status OR (NEW.case_type = 'account_action' AND NEW.status = 'applied' AND r.outcome = 'approved'))
          AND u.role IN ('reviewer', 'ops_admin', 'finance_compliance')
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

-- A write-back is created only for an approved action, and its delivery state is the only
-- thing that changes on it.
-- +goose StatementBegin
CREATE FUNCTION check_write_back_is_approved() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM cases WHERE id = NEW.action_id AND status IN ('approved', 'applied')) THEN
        RAISE EXCEPTION 'write-back for % without an approved action', NEW.action_id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER write_backs_need_approval BEFORE INSERT ON write_backs
    FOR EACH ROW EXECUTE FUNCTION check_write_back_is_approved();

CREATE TRIGGER account_action_rules_append_only BEFORE UPDATE OR DELETE ON account_action_rules
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER account_actions_append_only BEFORE UPDATE OR DELETE ON account_actions
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER account_findings_append_only BEFORE UPDATE OR DELETE ON account_findings
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER account_actions_no_truncate BEFORE TRUNCATE ON account_actions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();

GRANT INSERT ON account_actions, write_backs, account_findings TO payout_review_app;
GRANT UPDATE (state, attempts, next_attempt_at, leased_until, last_error, response, applied_at,
    confirmed_by, failed_case_id) ON write_backs TO payout_review_app;
GRANT SELECT, INSERT, UPDATE ON sim_admin_accounts, sim_admin_requests TO payout_review_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'account actions and their write-backs are audit history; this migration is never reversed';
END $$;
-- +goose StatementEnd
