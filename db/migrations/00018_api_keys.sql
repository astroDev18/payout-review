-- API keys for the operator's own systems (the platform role): long-lived, issued by an ops admin,
-- shown once, revocable. Only a hash of the secret is stored. Two keys can be live at once, so a
-- key is rotated by issuing the new one, switching over, then revoking the old.

-- +goose Up
CREATE TABLE api_keys (
    id          uuid         PRIMARY KEY,
    key_id      varchar(16)  NOT NULL UNIQUE, -- The public part, inside the key: prk_<key_id>_<secret>.
    user_id     varchar(64)  NOT NULL REFERENCES users (id),
    -- SHA-256 of the secret. The secret is 256 random bits, so a slow hash adds nothing.
    secret_hash bytea        NOT NULL,
    label       text         NOT NULL,
    created_by  varchar(64)  NOT NULL REFERENCES users (id),
    created_at  timestamptz  NOT NULL,
    revoked_at  timestamptz,
    revoked_by  varchar(64)  REFERENCES users (id),
    CONSTRAINT revocation_names_who CHECK ((revoked_at IS NULL) = (revoked_by IS NULL)),
    CONSTRAINT secret_hash_is_a_hash CHECK (octet_length(secret_hash) = 32) -- Never anything bigger.
);
CREATE INDEX api_keys_user ON api_keys (user_id);

-- A key changes once: when it's revoked. It's never revived, edited or deleted.
-- +goose StatementBegin
CREATE FUNCTION check_api_key_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.revoked_at IS NOT NULL THEN
        RAISE EXCEPTION 'a revoked key stays revoked' USING ERRCODE = 'restrict_violation';
    END IF;
    IF (NEW.id, NEW.key_id, NEW.user_id, NEW.secret_hash, NEW.label, NEW.created_by, NEW.created_at)
        IS DISTINCT FROM (OLD.id, OLD.key_id, OLD.user_id, OLD.secret_hash, OLD.label, OLD.created_by, OLD.created_at) THEN
        RAISE EXCEPTION 'a key is only ever revoked, never edited' USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER api_keys_revoke_only BEFORE UPDATE ON api_keys
    FOR EACH ROW EXECUTE FUNCTION check_api_key_change();
CREATE TRIGGER api_keys_never_deleted BEFORE DELETE ON api_keys
    FOR EACH ROW EXECUTE FUNCTION reject_history_change();
CREATE TRIGGER api_keys_no_truncate BEFORE TRUNCATE ON api_keys
    FOR EACH STATEMENT EXECUTE FUNCTION reject_history_change();

-- Issuing and revoking a key are account events like any other.
ALTER TABLE account_events DROP CONSTRAINT account_events_event_check;
ALTER TABLE account_events ADD CONSTRAINT account_events_event_check CHECK (event IN (
    'created', 'role_changed', 'disabled', 'credentials_reset', 'mfa_enrolled',
    'signed_in', 'sign_in_failed', 'locked', 'signed_out', 'key_issued', 'key_revoked'));

GRANT SELECT, INSERT ON api_keys TO payout_review_app;
GRANT UPDATE (revoked_at, revoked_by) ON api_keys TO payout_review_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'API keys and their history are kept; this migration is never reversed';
END $$;
-- +goose StatementEnd
