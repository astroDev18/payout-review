-- Step 8: document verification. A case that needs proof (ID, selfie, proof of address, bank
-- statement) opens a document request. The documents stay with the operator's KYC vendor: we
-- store only the vendor's references and results, never a file. A reviewer works a checklist per
-- document; the messages to the customer are drafted from versioned templates and sent through
-- the helpdesk only when a person presses send. A request past its deadline expires and becomes a
-- task for the risk lead; it is never closed as fine.

-- +goose Up

-- The system actor for the document worker: vendor requests, results, reminders and expiry.
INSERT INTO users (id, role) VALUES ('documents', 'system');

-- Why documents are asked for. These key the procedures, as every case type's reasons do.
INSERT INTO reason_codes (case_type, reason_code) VALUES
    ('document_request', 'kyc_refresh'),
    ('document_request', 'name_mismatch'),
    ('document_request', 'address_mismatch'),
    ('document_request', 'source_of_funds'),
    ('document_request', 'restriction_review');

-- The risk lead's task when a request expires.
INSERT INTO case_types (case_type, initial_status, requires_recommendation) VALUES
    ('document_overdue', 'open', false);
INSERT INTO case_statuses (case_type, status, needs_assignee, reassignable, decidable, requires_decision) VALUES
    ('document_overdue', 'open',      false, false, false, NULL),
    ('document_overdue', 'triaging',  true,  true,  true,  NULL),
    ('document_overdue', 'resolved',  true,  false, false, 'approve'),
    ('document_overdue', 'dismissed', true,  false, false, 'reject');
INSERT INTO case_transitions (case_type, from_status, to_status, same_assignee) VALUES
    ('document_overdue', 'open',     'triaging',  false),
    ('document_overdue', 'triaging', 'resolved',  true),
    ('document_overdue', 'triaging', 'dismissed', true);
INSERT INTO reason_codes (case_type, reason_code) VALUES ('document_overdue', 'deadline_passed');

ALTER TABLE case_links DROP CONSTRAINT case_links_reason_check;
ALTER TABLE case_links ADD CONSTRAINT case_links_reason_check CHECK (reason IN (
    'blocked_by_status', 'silenced_by_outage', 'opened_from', 'proposed_from', 'conflicts_with', 'write_back_of',
    'follow_up_of', 'overdue_of'));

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
    'account_mismatch_found',
    'documents_requested', 'vendor_request_created', 'vendor_unreachable', 'vendor_reachable',
    'document_received', 'document_attached', 'document_checked', 'vendor_disagreement',
    'document_accepted', 'document_rejected', 'document_viewed', 'documents_received',
    'documents_accepted', 'documents_rejected', 'expired', 'follow_up_requested',
    'message_drafted', 'message_sent', 'message_send_failed', 'message_discarded', 'template_published'));

-- What each kind of document is checked for. A document is accepted only when every check on
-- its list was last recorded as a pass by a person.
CREATE TABLE document_checklist (
    kind        varchar(32) NOT NULL CHECK (kind IN ('photo_id', 'selfie', 'proof_of_address', 'bank_statement')),
    check_name  varchar(32) NOT NULL CHECK (check_name IN ('name_matches', 'not_expired', 'address_matches', 'bank_account_matches', 'likeness_matches')),
    position    integer     NOT NULL,
    PRIMARY KEY (kind, check_name)
);
INSERT INTO document_checklist (kind, check_name, position) VALUES
    ('photo_id',         'name_matches',         1),
    ('photo_id',         'not_expired',          2),
    ('selfie',           'likeness_matches',     1),
    ('proof_of_address', 'name_matches',         1),
    ('proof_of_address', 'address_matches',      2),
    ('proof_of_address', 'not_expired',          3),
    ('bank_statement',   'name_matches',         1),
    ('bank_statement',   'bank_account_matches', 2);

-- One request: what was asked, why, from which case, and its delivery to the vendor. The first
-- block never changes; the delivery block is the only thing the worker updates (see the grants).
CREATE TABLE document_requests (
    id                      uuid         PRIMARY KEY REFERENCES cases (id),
    case_type               varchar(32)  NOT NULL DEFAULT 'document_request' CHECK (case_type = 'document_request'),
    customer_id             varchar(64)  NOT NULL REFERENCES customers (id),
    reason_code             varchar(64)  NOT NULL,
    reason                  text         NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 2000),
    requested_from          uuid         REFERENCES cases (id),
    follow_up_of            uuid         REFERENCES document_requests (id),
    propose_unrestrict      boolean      NOT NULL,
    deadline_days           integer      NOT NULL CHECK (deadline_days BETWEEN 1 AND 60),
    requested_by            varchar(64)  NOT NULL REFERENCES users (id),
    requested_at            timestamptz  NOT NULL,
    vendor                  varchar(64)  NOT NULL,
    idempotency_key         uuid         NOT NULL UNIQUE,
    -- Delivery. The deadline starts when the request reaches the customer, so time the vendor
    -- was down is never counted against them.
    vendor_request_id       varchar(200),
    vendor_state            varchar(16)  NOT NULL CHECK (vendor_state IN ('pending', 'created', 'unreachable')),
    vendor_attempts         integer      NOT NULL DEFAULT 0,
    next_vendor_attempt_at  timestamptz  NOT NULL,
    vendor_error            text,
    vendor_down_since       timestamptz,
    deadline                timestamptz,
    next_reminder_at        timestamptz,
    reminders_drafted       integer      NOT NULL DEFAULT 0,
    overdue_case_id         uuid         REFERENCES cases (id),
    FOREIGN KEY (case_type, reason_code) REFERENCES reason_codes (case_type, reason_code),
    CONSTRAINT created_has_deadline CHECK (vendor_request_id IS NULL OR deadline IS NOT NULL)
);
CREATE INDEX document_requests_customer ON document_requests (customer_id);

-- One asked-for document: the vendor's reference and result once it arrives, never the file.
CREATE TABLE document_items (
    id                   bigint       GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    request_id           uuid         NOT NULL REFERENCES document_requests (id),
    kind                 varchar(32)  NOT NULL CHECK (kind IN ('photo_id', 'selfie', 'proof_of_address', 'bank_statement')),
    state                varchar(16)  NOT NULL CHECK (state IN ('requested', 'received', 'accepted', 'rejected')),
    vendor_document_ref  varchar(200),
    vendor_result        varchar(16)  CHECK (vendor_result IN ('passed', 'failed', 'wrong_document')),
    vendor_findings      jsonb,       -- The vendor's per-check yes/no; no document content.
    received_via         varchar(16)  CHECK (received_via IN ('vendor', 'manual')),
    received_at          timestamptz,
    attached_by          varchar(64)  REFERENCES users (id),
    attach_note          text,
    decided_by           varchar(64)  REFERENCES users (id),
    decided_at           timestamptz,
    reject_reason        text,
    UNIQUE (request_id, kind),
    CONSTRAINT received_has_reference CHECK (
        state = 'requested' OR (vendor_document_ref IS NOT NULL AND received_at IS NOT NULL AND received_via IS NOT NULL)),
    CONSTRAINT manual_has_person CHECK (received_via IS DISTINCT FROM 'manual' OR (attached_by IS NOT NULL AND btrim(coalesce(attach_note, '')) <> '')),
    CONSTRAINT decided_has_person CHECK (state NOT IN ('accepted', 'rejected') OR (decided_by IS NOT NULL AND decided_at IS NOT NULL)),
    CONSTRAINT rejected_has_reason CHECK (state <> 'rejected' OR btrim(coalesce(reject_reason, '')) <> '')
);

-- Each checklist answer, as a person gave it, beside what the vendor said. A disagreement is kept:
-- the reviewer's call stands and the vendor's is on record.
CREATE TABLE document_checks (
    id           bigint       GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    item_id      bigint       NOT NULL REFERENCES document_items (id),
    kind         varchar(32)  NOT NULL,
    check_name   varchar(32)  NOT NULL,
    result       varchar(8)   NOT NULL CHECK (result IN ('pass', 'fail')),
    note         text         CHECK (note IS NULL OR length(note) <= 2000),
    vendor_said  varchar(8)   CHECK (vendor_said IN ('pass', 'fail')),
    disagrees    boolean      GENERATED ALWAYS AS (vendor_said IS NOT NULL AND vendor_said <> result) STORED,
    checked_by   varchar(64)  NOT NULL REFERENCES users (id),
    checked_at   timestamptz  NOT NULL,
    FOREIGN KEY (kind, check_name) REFERENCES document_checklist (kind, check_name),
    CONSTRAINT fail_has_note CHECK (result = 'pass' OR btrim(coalesce(note, '')) <> '')
);
CREATE INDEX document_checks_item ON document_checks (item_id, check_name, id DESC);

-- Message templates, versioned and published with a note like procedures, so the operator owns
-- the wording and every change is on the record. Version 0 is built in.
CREATE TABLE message_template_versions (
    id            bigint       GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
    template      varchar(32)  NOT NULL CHECK (template IN ('document_request', 'document_reminder', 'document_follow_up')),
    version       integer      NOT NULL CHECK (version >= 1),
    subject       varchar(200) NOT NULL CHECK (btrim(subject) <> ''),
    body          text         NOT NULL CHECK (btrim(body) <> '' AND length(body) <= 5000),
    note          text         NOT NULL CHECK (btrim(note) <> '' AND length(note) <= 2000),
    published_by  varchar(64)  NOT NULL REFERENCES users (id),
    published_at  timestamptz  NOT NULL,
    UNIQUE (template, version)
);

-- A message to the customer through the helpdesk: drafted by the system or a person, sent only
-- when a person presses send. The idempotency key makes a re-press safe.
CREATE TABLE outbound_messages (
    id                  uuid         PRIMARY KEY,
    case_id             uuid         NOT NULL REFERENCES cases (id),
    customer_id         varchar(64)  NOT NULL REFERENCES customers (id),
    kind                varchar(16)  NOT NULL CHECK (kind IN ('request', 'reminder', 'follow_up')),
    template            varchar(32)  NOT NULL,
    template_version    integer      NOT NULL,
    subject             varchar(200) NOT NULL,
    body                text         NOT NULL CHECK (length(body) <= 5000),
    drafted_by          varchar(64)  NOT NULL REFERENCES users (id),
    drafted_at          timestamptz  NOT NULL,
    idempotency_key     uuid         NOT NULL UNIQUE,
    state               varchar(16)  NOT NULL CHECK (state IN ('draft', 'sending', 'sent', 'failed', 'discarded')),
    final_body          text         CHECK (final_body IS NULL OR length(final_body) <= 5000),
    sent_by             varchar(64)  REFERENCES users (id),
    sent_at             timestamptz,
    helpdesk_ticket_id  varchar(200),
    last_error          text,
    discarded_by        varchar(64)  REFERENCES users (id),
    CONSTRAINT sending_has_sender CHECK (state NOT IN ('sending', 'sent', 'failed') OR (sent_by IS NOT NULL AND final_body IS NOT NULL)),
    CONSTRAINT sent_has_ticket CHECK (state <> 'sent' OR (sent_at IS NOT NULL AND helpdesk_ticket_id IS NOT NULL)),
    CONSTRAINT discarded_has_person CHECK (state <> 'discarded' OR discarded_by IS NOT NULL)
);
CREATE INDEX outbound_messages_case ON outbound_messages (case_id);

-- The demo's simulated KYC vendor and helpdesk (Zendesk-shaped). Not our data: they stand in for
-- the operator's systems. The vendor's files are kept in the simulator's memory, never here.
CREATE TABLE sim_kyc_requests (
    vendor_request_id  varchar(200) PRIMARY KEY,
    idempotency_key    uuid         NOT NULL UNIQUE,
    customer_id        varchar(64)  NOT NULL,
    kinds              text[]       NOT NULL,
    created_at         timestamptz  NOT NULL
);
CREATE TABLE sim_kyc_documents (
    document_ref       varchar(200) PRIMARY KEY,
    vendor_request_id  varchar(200) REFERENCES sim_kyc_requests (vendor_request_id),
    customer_id        varchar(64)  NOT NULL,
    kind               varchar(32)  NOT NULL,
    result             varchar(16)  NOT NULL,
    findings           jsonb        NOT NULL,
    uploaded_at        timestamptz  NOT NULL
);
CREATE TABLE sim_helpdesk_tickets (
    ticket_id        varchar(200) PRIMARY KEY,
    idempotency_key  uuid         NOT NULL UNIQUE,
    customer_id      varchar(64)  NOT NULL,
    subject          text         NOT NULL,
    body             text         NOT NULL,
    created_at       timestamptz  NOT NULL
);

-- Guards.

-- Checklist answers and item decisions come from people, never a system actor or the automated
-- reviewer; a message is sent only by a person.
-- +goose StatementBegin
CREATE FUNCTION is_person(user_id varchar) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT 1 FROM users WHERE id = user_id AND role IN ('reviewer', 'ops_admin', 'finance_compliance'))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION check_document_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT is_person(NEW.checked_by) THEN
        RAISE EXCEPTION 'document check by % is not by a person', NEW.checked_by USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER document_checks_by_a_person BEFORE INSERT ON document_checks
    FOR EACH ROW EXECUTE FUNCTION check_document_check();

-- An accepted document has every check on its list last answered "pass" by a person, and is
-- decided by a person. A rejected one by a person, with a reason (the CHECK above).
-- +goose StatementBegin
CREATE FUNCTION check_document_item() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state IN ('accepted', 'rejected') AND NOT is_person(NEW.decided_by) THEN
        RAISE EXCEPTION 'document % is % without a person''s decision', NEW.id, NEW.state USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.state = 'accepted' AND EXISTS (
        SELECT 1 FROM document_checklist l
        WHERE l.kind = NEW.kind AND coalesce((
            SELECT c.result FROM document_checks c
            WHERE c.item_id = NEW.id AND c.check_name = l.check_name ORDER BY c.id DESC LIMIT 1), 'missing') <> 'pass'
    ) THEN
        RAISE EXCEPTION 'document % is accepted without every check passed', NEW.id USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER document_items_decided_by_a_person BEFORE INSERT OR UPDATE ON document_items
    FOR EACH ROW EXECUTE FUNCTION check_document_item();

-- A request is accepted only when every document on it is accepted.
-- +goose StatementBegin
CREATE FUNCTION check_documents_accepted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.case_type = 'document_request' AND NEW.status = 'accepted' AND EXISTS (
        SELECT 1 FROM document_items WHERE request_id = NEW.id AND state <> 'accepted'
    ) THEN
        RAISE EXCEPTION 'document request % is accepted with a document not accepted', NEW.id USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER documents_accepted_in_full AFTER INSERT OR UPDATE OF status ON cases
    DEFERRABLE INITIALLY IMMEDIATE
    FOR EACH ROW EXECUTE FUNCTION check_documents_accepted();

-- +goose StatementBegin
CREATE FUNCTION check_message_sender() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state IN ('sending', 'sent') AND NOT is_person(NEW.sent_by) THEN
        RAISE EXCEPTION 'message % is % without a person pressing send', NEW.id, NEW.state USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'UPDATE' AND ROW(NEW.id, NEW.case_id, NEW.customer_id, NEW.kind, NEW.template, NEW.template_version,
            NEW.subject, NEW.body, NEW.drafted_by, NEW.drafted_at, NEW.idempotency_key)
        IS DISTINCT FROM ROW(OLD.id, OLD.case_id, OLD.customer_id, OLD.kind, OLD.template, OLD.template_version,
            OLD.subject, OLD.body, OLD.drafted_by, OLD.drafted_at, OLD.idempotency_key) THEN
        RAISE EXCEPTION 'message % draft cannot change; the sent text is kept in final_body', NEW.id USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.state IN ('sent', 'discarded') THEN
        RAISE EXCEPTION 'message % is % and final', NEW.id, OLD.state USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER outbound_messages_sent_by_a_person BEFORE INSERT OR UPDATE ON outbound_messages
    FOR EACH ROW EXECUTE FUNCTION check_message_sender();

-- The rest is history.
CREATE TRIGGER document_checklist_append_only BEFORE UPDATE OR DELETE ON document_checklist
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER document_checks_append_only BEFORE UPDATE OR DELETE ON document_checks
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER message_template_versions_append_only BEFORE UPDATE OR DELETE ON message_template_versions
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER document_requests_no_delete BEFORE DELETE ON document_requests
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER document_items_no_delete BEFORE DELETE ON document_items
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER outbound_messages_no_delete BEFORE DELETE ON outbound_messages
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();

GRANT INSERT ON document_requests, document_items, document_checks, message_template_versions, outbound_messages TO payout_review_app;
GRANT UPDATE (vendor_request_id, vendor_state, vendor_attempts, next_vendor_attempt_at, vendor_error,
    vendor_down_since, deadline, next_reminder_at, reminders_drafted, overdue_case_id) ON document_requests TO payout_review_app;
GRANT UPDATE (state, vendor_document_ref, vendor_result, vendor_findings, received_via, received_at,
    attached_by, attach_note, decided_by, decided_at, reject_reason) ON document_items TO payout_review_app;
GRANT UPDATE (state, final_body, sent_by, sent_at, helpdesk_ticket_id, last_error, discarded_by) ON outbound_messages TO payout_review_app;
GRANT SELECT, INSERT ON sim_kyc_requests, sim_kyc_documents, sim_helpdesk_tickets TO payout_review_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'document requests, checks and messages are audit history; this migration is never reversed';
END $$;
-- +goose StatementEnd
