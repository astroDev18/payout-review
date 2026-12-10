-- The integrations page shows when each partner last sent us something, and how much in the last
-- day. These indexes keep that a short index read however long the history grows.

-- +goose Up
CREATE INDEX ingest_events_received ON ingest_events (received_at);
CREATE INDEX withdrawals_requested ON withdrawals (requested_at);
CREATE INDEX processor_events_recorded ON processor_events (adapter, recorded_at);
CREATE INDEX provider_events_received ON provider_events (received_at);

-- +goose Down
DROP INDEX provider_events_received;
DROP INDEX processor_events_recorded;
DROP INDEX withdrawals_requested;
DROP INDEX ingest_events_received;
