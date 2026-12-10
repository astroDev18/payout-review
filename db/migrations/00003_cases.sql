-- Every piece of risk work is a case. A case owns the shared lifecycle (status, assignee); its
-- subject table (withdrawals now, chargebacks and others later) owns what the case is about.

-- +goose Up

-- The state machines, as data: one definition that both the code and the triggers read.
CREATE TABLE case_types (
    case_type               varchar(32) PRIMARY KEY,
    initial_status          varchar(32) NOT NULL,
    -- Whether a case must carry a recommendation from the checks before it leaves its first status.
    requires_recommendation boolean     NOT NULL
);

CREATE TABLE case_statuses (
    case_type         varchar(32) NOT NULL REFERENCES case_types (case_type),
    status            varchar(32) NOT NULL,
    needs_assignee    boolean     NOT NULL, -- A person owns the case in this status.
    reassignable      boolean     NOT NULL, -- Ops may hand it to another person without moving it.
    decidable         boolean     NOT NULL, -- The assignee may record a decision here.
    -- The decision a case in this status must be backed by: 'approve', 'reject', or none.
    requires_decision varchar(16) CHECK (requires_decision IN ('approve', 'reject')),
    PRIMARY KEY (case_type, status)
);

CREATE TABLE case_transitions (
    case_type     varchar(32) NOT NULL,
    from_status   varchar(32) NOT NULL,
    to_status     varchar(32) NOT NULL,
    same_assignee boolean     NOT NULL, -- The move keeps whoever owns the case.
    PRIMARY KEY (case_type, from_status, to_status),
    FOREIGN KEY (case_type, from_status) REFERENCES case_statuses (case_type, status),
    FOREIGN KEY (case_type, to_status) REFERENCES case_statuses (case_type, status)
);

-- The definitions are history too: a changed graph would rewrite what past moves meant.
CREATE TRIGGER case_types_append_only BEFORE UPDATE OR DELETE ON case_types
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER case_statuses_append_only BEFORE UPDATE OR DELETE ON case_statuses
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER case_transitions_append_only BEFORE UPDATE OR DELETE ON case_transitions
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();

INSERT INTO case_types (case_type, initial_status, requires_recommendation) VALUES
    ('withdrawal',       'received',  true),
    ('chargeback',       'declined',  false),
    ('decline',          'declined',  false),
    ('alert',            'open',      false),
    ('account_action',   'proposed',  false),
    ('document_request', 'requested', false),
    ('trade_review',     'opened',    false);

INSERT INTO case_statuses (case_type, status, needs_assignee, reassignable, decidable, requires_decision) VALUES
    ('withdrawal', 'received',  false, false, false, NULL),
    ('withdrawal', 'queued',    false, false, false, NULL),
    ('withdrawal', 'claimed',   true,  true,  true,  NULL),
    ('withdrawal', 'on_hold',   true,  true,  false, NULL),
    ('withdrawal', 'approved',  true,  false, false, 'approve'),
    ('withdrawal', 'rejected',  true,  false, false, 'reject'),
    ('withdrawal', 'submitted', true,  false, false, 'approve'),
    ('withdrawal', 'paid',      true,  false, false, 'approve'),
    ('withdrawal', 'failed',    true,  false, false, 'approve'),

    ('chargeback', 'declined',     false, false, false, NULL),
    ('chargeback', 'under_review', true,  true,  true,  NULL),
    ('chargeback', 'resolved',     true,  false, false, 'approve'),
    ('chargeback', 'written_off',  true,  false, false, 'reject'),

    ('decline', 'declined',     false, false, false, NULL),
    ('decline', 'under_review', true,  true,  true,  NULL),
    ('decline', 'resolved',     true,  false, false, 'approve'),
    ('decline', 'written_off',  true,  false, false, 'reject'),

    ('alert', 'open',      false, false, false, NULL),
    ('alert', 'triaging',  true,  true,  true,  NULL),
    ('alert', 'actioned',  true,  false, false, 'approve'),
    ('alert', 'dismissed', true,  false, false, 'reject'),

    ('account_action', 'proposed', false, false, false, NULL),
    ('account_action', 'claimed',  true,  true,  true,  NULL),
    ('account_action', 'approved', true,  false, false, 'approve'),
    ('account_action', 'applied',  true,  false, false, 'approve'),
    ('account_action', 'rejected', true,  false, false, 'reject'),

    ('document_request', 'requested',    false, false, false, NULL),
    ('document_request', 'received',     false, false, false, NULL),
    ('document_request', 'under_review', true,  true,  true,  NULL),
    ('document_request', 'accepted',     true,  false, false, 'approve'),
    ('document_request', 'rejected',     true,  false, false, 'reject'),
    ('document_request', 'expired',      false, false, false, NULL),

    ('trade_review', 'opened',       false, false, false, NULL),
    ('trade_review', 'under_review', true,  true,  true,  NULL),
    ('trade_review', 'escalated',    true,  true,  true,  NULL),
    ('trade_review', 'decided',      true,  false, false, 'approve');

INSERT INTO case_transitions (case_type, from_status, to_status, same_assignee) VALUES
    ('withdrawal', 'received',  'queued',    false),
    ('withdrawal', 'queued',    'claimed',   false),
    ('withdrawal', 'claimed',   'on_hold',   true),
    ('withdrawal', 'claimed',   'approved',  true),
    ('withdrawal', 'claimed',   'rejected',  true),
    ('withdrawal', 'on_hold',   'claimed',   true),
    ('withdrawal', 'approved',  'submitted', true),
    ('withdrawal', 'approved',  'paid',      true),
    ('withdrawal', 'approved',  'failed',    true),
    ('withdrawal', 'submitted', 'paid',      true),
    ('withdrawal', 'submitted', 'failed',    true),

    ('chargeback', 'declined',     'under_review', false),
    ('chargeback', 'under_review', 'resolved',     true),
    ('chargeback', 'under_review', 'written_off',  true),

    ('decline', 'declined',     'under_review', false),
    ('decline', 'under_review', 'resolved',     true),
    ('decline', 'under_review', 'written_off',  true),

    ('alert', 'open',     'triaging',  false),
    ('alert', 'triaging', 'actioned',  true),
    ('alert', 'triaging', 'dismissed', true),

    ('account_action', 'proposed', 'claimed',  false),
    ('account_action', 'claimed',  'approved', true),
    ('account_action', 'claimed',  'rejected', true),
    ('account_action', 'approved', 'applied',  true),

    ('document_request', 'requested',    'received',     false),
    ('document_request', 'requested',    'expired',      false),
    ('document_request', 'received',     'under_review', false),
    ('document_request', 'under_review', 'accepted',     true),
    ('document_request', 'under_review', 'rejected',     true),

    ('trade_review', 'opened',       'under_review', false),
    ('trade_review', 'under_review', 'escalated',    false),
    ('trade_review', 'under_review', 'decided',      true),
    ('trade_review', 'escalated',    'decided',      true);

CREATE TABLE cases (
    id                uuid        PRIMARY KEY,
    case_type         varchar(32) NOT NULL REFERENCES case_types (case_type),
    customer_id       varchar(64) NOT NULL REFERENCES customers (id),
    status            varchar(32) NOT NULL,
    assignee_id       varchar(64) REFERENCES users (id),
    created_by        varchar(64) NOT NULL REFERENCES users (id),
    opened_at         timestamptz NOT NULL,
    status_changed_at timestamptz NOT NULL,
    FOREIGN KEY (case_type, status) REFERENCES case_statuses (case_type, status)
);
CREATE INDEX cases_queue ON cases (case_type, status, opened_at, id);
CREATE INDEX cases_assignee ON cases (assignee_id);
CREATE INDEX cases_customer ON cases (customer_id);

-- Every existing withdrawal becomes a case with the same ID, so its history stays attached.
INSERT INTO cases (id, case_type, customer_id, status, assignee_id, created_by, opened_at, status_changed_at)
SELECT id, 'withdrawal', customer_id, status, reviewer_id, created_by, requested_at, status_changed_at
FROM withdrawals;

-- The old withdrawal-only guards read columns that now live on cases; they are replaced below.
DROP TRIGGER withdrawal_lifecycle ON withdrawals;
DROP TRIGGER withdrawal_status_is_backed ON withdrawals;
DROP TRIGGER decision_is_legitimate ON decisions;
DROP TRIGGER no_recommendation_after_decision ON recommendations;
DROP FUNCTION enforce_withdrawal_lifecycle();
DROP FUNCTION check_status_is_backed();
DROP FUNCTION check_decision_is_legitimate();
DROP FUNCTION reject_recommendation_after_decision();

ALTER TABLE withdrawals DROP CONSTRAINT reviewer_set_once_claimed;
DROP INDEX withdrawals_queue;
DROP INDEX withdrawals_reviewer;
ALTER TABLE withdrawals DROP COLUMN status;
ALTER TABLE withdrawals DROP COLUMN reviewer_id;
ALTER TABLE withdrawals DROP COLUMN status_changed_at;
-- Deferred: intake inserts the case and its withdrawal in one transaction, in either order.
ALTER TABLE withdrawals ADD CONSTRAINT withdrawal_is_a_case
    FOREIGN KEY (id) REFERENCES cases (id) DEFERRABLE INITIALLY DEFERRED;

-- History is about the case, whatever its type.
ALTER TABLE audit_events RENAME COLUMN withdrawal_id TO case_id;
ALTER TABLE audit_events DROP CONSTRAINT audit_events_withdrawal_id_fkey;
ALTER TABLE audit_events ADD FOREIGN KEY (case_id) REFERENCES cases (id);
ALTER INDEX audit_events_withdrawal RENAME TO audit_events_case;

ALTER TABLE recommendations RENAME COLUMN withdrawal_id TO case_id;
ALTER TABLE recommendations DROP CONSTRAINT recommendations_withdrawal_id_fkey;
ALTER TABLE recommendations ADD FOREIGN KEY (case_id) REFERENCES cases (id);
ALTER INDEX recommendations_withdrawal RENAME TO recommendations_case;

ALTER TABLE decisions RENAME COLUMN withdrawal_id TO case_id;
ALTER TABLE decisions DROP CONSTRAINT decisions_withdrawal_id_fkey;
ALTER TABLE decisions ADD FOREIGN KEY (case_id) REFERENCES cases (id);
ALTER TABLE decisions RENAME CONSTRAINT decisions_withdrawal_id_key TO decisions_case_id_key;

-- A withdrawal as the existing code reads it: the request, plus its case's lifecycle.
CREATE VIEW withdrawal_cases AS
SELECT w.id, w.external_reference, w.customer_id, w.payout_method_id, w.amount_cents, w.currency,
       c.status, c.assignee_id AS reviewer_id, w.created_by, w.requested_at,
       w.customer_requested_at, c.status_changed_at
FROM withdrawals w
JOIN cases c ON c.id = w.id;

-- Guards, generic over every case type.

-- +goose StatementBegin
CREATE FUNCTION enforce_case_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    target       case_statuses%ROWTYPE;
    first_status varchar(32);
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'case % cannot be deleted', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    SELECT * INTO target FROM case_statuses WHERE case_type = NEW.case_type AND status = NEW.status;
    IF (NEW.assignee_id IS NOT NULL) <> target.needs_assignee THEN
        RAISE EXCEPTION 'a % case that is % % an assignee', NEW.case_type, NEW.status,
            CASE WHEN target.needs_assignee THEN 'needs' ELSE 'cannot have' END
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'INSERT' THEN
        SELECT initial_status INTO first_status FROM case_types WHERE case_type = NEW.case_type;
        IF NEW.status <> first_status THEN
            RAISE EXCEPTION 'a new % case must start %', NEW.case_type, first_status
                USING ERRCODE = 'restrict_violation';
        END IF;
        RETURN NEW;
    END IF;
    IF ROW(NEW.id, NEW.case_type, NEW.customer_id, NEW.created_by, NEW.opened_at)
       IS DISTINCT FROM ROW(OLD.id, OLD.case_type, OLD.customer_id, OLD.created_by, OLD.opened_at) THEN
        RAISE EXCEPTION 'what case % is about cannot change', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM case_transitions WHERE case_type = OLD.case_type AND from_status = OLD.status) THEN
        RAISE EXCEPTION '% case % is % and final', OLD.case_type, OLD.id, OLD.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    -- Staying put is only a reassignment, and only where the status allows one.
    IF NEW.status = OLD.status AND target.reassignable AND NEW.assignee_id IS DISTINCT FROM OLD.assignee_id THEN
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM case_transitions t
        WHERE t.case_type = NEW.case_type AND t.from_status = OLD.status AND t.to_status = NEW.status
          AND (NOT t.same_assignee OR NEW.assignee_id IS NOT DISTINCT FROM OLD.assignee_id)
    ) THEN
        RAISE EXCEPTION 'a % case cannot move from % to %', NEW.case_type, OLD.status, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

-- Checked at commit: a status that stands for a decision is backed by that decision, made by a
-- reviewer; and a case whose type needs a recommendation never leaves its first status without one.
-- +goose StatementBegin
CREATE FUNCTION check_case_status_is_backed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    needed varchar(16);
BEGIN
    SELECT requires_decision INTO needed FROM case_statuses
    WHERE case_type = NEW.case_type AND status = NEW.status;
    IF needed IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM decisions d JOIN users u ON u.id = d.decided_by
        WHERE d.case_id = NEW.id AND u.role = 'reviewer' AND d.outcome = needed
    ) THEN
        RAISE EXCEPTION 'case % is % without a reviewer''s decision', NEW.id, NEW.status
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.status <> (SELECT initial_status FROM case_types WHERE case_type = NEW.case_type)
       AND (SELECT requires_recommendation FROM case_types WHERE case_type = NEW.case_type)
       AND NOT EXISTS (SELECT 1 FROM recommendations WHERE case_id = NEW.id) THEN
        RAISE EXCEPTION 'case % left its first status without a recommendation', NEW.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION check_decision_is_legitimate() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM cases c
        JOIN case_statuses s ON s.case_type = c.case_type AND s.status = c.status
        JOIN users u ON u.id = NEW.decided_by
        WHERE c.id = NEW.case_id AND s.decidable AND c.assignee_id = NEW.decided_by AND u.role = 'reviewer'
    ) THEN
        RAISE EXCEPTION 'only the assigned reviewer can decide a case, and only while it is open to decision'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM recommendations WHERE id = NEW.recommendation_id AND case_id = NEW.case_id
    ) THEN
        RAISE EXCEPTION 'a decision must cite a recommendation for its own %',
            (SELECT case_type FROM cases WHERE id = NEW.case_id) USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION reject_recommendation_after_decision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM decisions WHERE case_id = NEW.case_id) THEN
        RAISE EXCEPTION 'case % is decided; its evidence is final', NEW.case_id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd

-- What a withdrawal asked for never changes, and a withdrawal is never deleted.
-- +goose StatementBegin
CREATE FUNCTION protect_withdrawal_request() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'withdrawal % cannot be deleted', OLD.id USING ERRCODE = 'restrict_violation';
    END IF;
    RAISE EXCEPTION 'the request details of withdrawal % cannot change', OLD.id
        USING ERRCODE = 'restrict_violation';
END $$;
-- +goose StatementEnd

-- A withdrawal row only ever belongs to a withdrawal case.
-- +goose StatementBegin
CREATE FUNCTION check_withdrawal_case_type() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM cases WHERE id = NEW.id AND case_type = 'withdrawal') THEN
        RAISE EXCEPTION 'withdrawal % has no withdrawal case', NEW.id USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER case_lifecycle BEFORE INSERT OR UPDATE OR DELETE ON cases
    FOR EACH ROW EXECUTE FUNCTION enforce_case_lifecycle();
CREATE TRIGGER cases_no_truncate BEFORE TRUNCATE ON cases
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();
CREATE CONSTRAINT TRIGGER case_status_is_backed AFTER INSERT OR UPDATE ON cases
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_case_status_is_backed();
CREATE TRIGGER decision_is_legitimate BEFORE INSERT ON decisions
    FOR EACH ROW EXECUTE FUNCTION check_decision_is_legitimate();
CREATE TRIGGER no_recommendation_after_decision BEFORE INSERT ON recommendations
    FOR EACH ROW EXECUTE FUNCTION reject_recommendation_after_decision();
CREATE TRIGGER withdrawal_request_is_fixed BEFORE UPDATE OR DELETE ON withdrawals
    FOR EACH ROW EXECUTE FUNCTION protect_withdrawal_request();
CREATE CONSTRAINT TRIGGER withdrawal_has_withdrawal_case AFTER INSERT ON withdrawals
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_withdrawal_case_type();

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'cases hold audit history; this migration is never reversed';
END $$;
-- +goose StatementEnd
