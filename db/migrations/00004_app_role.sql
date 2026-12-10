-- The API and jobs connect as a member of payout_review_app, never as the schema owner. The role
-- can read everything and write only what the service writes; it can't UPDATE, DELETE or TRUNCATE
-- history, so a bug or a stolen app password can't rewrite the past (the triggers stay as well).

-- +goose Up
-- +goose StatementBegin
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'payout_review_app') THEN
        CREATE ROLE payout_review_app NOLOGIN;
    END IF;
END $$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO payout_review_app;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO payout_review_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO payout_review_app;

-- Append-only history and records: insert, never change.
GRANT INSERT ON withdrawals, recommendations, decisions, audit_events, provider_events,
    reconciliation_findings, idempotency_keys, ingest_events, ledger_entries, customer_devices
    TO payout_review_app;

-- A case's status and assignee move; nothing else about it does (the trigger checks which columns).
GRANT INSERT, UPDATE ON cases TO payout_review_app;

-- Upstream mirrors: ingest upserts them (INSERT ... ON CONFLICT DO UPDATE needs both).
GRANT INSERT, UPDATE ON customers, payment_methods, deposits, bets, bonuses, risk_alerts, payout_history
    TO payout_review_app;

-- Customer logins from ingest, and the demo cast. Roles are fixed at insert; nothing updates users.
GRANT INSERT ON users TO payout_review_app;

-- Tables added by later migrations start read-only for the app, until a migration grants more.
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO payout_review_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE ON SEQUENCES TO payout_review_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'removing the app role would leave the API without access; never reversed';
END $$;
-- +goose StatementEnd
