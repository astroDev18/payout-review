-- +goose Up
-- The demo's simulated operator admin was renamed. Databases created before the rename
-- still have the old table names; new ones already have the new names, so this is a no-op there.
ALTER TABLE IF EXISTS sim_nova_accounts RENAME TO sim_admin_accounts;
ALTER TABLE IF EXISTS sim_nova_requests RENAME TO sim_admin_requests;

-- +goose Down
SELECT 1;
