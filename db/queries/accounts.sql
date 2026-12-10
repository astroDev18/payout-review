-- name: GetCredentialsForUpdate :one
SELECT * FROM staff_credentials WHERE user_id = $1 FOR UPDATE;

-- name: InsertCredentials :exec
INSERT INTO staff_credentials (user_id, password_hash, created_at) VALUES ($1, $2, $3);

-- name: RecordSignInFailure :exec
UPDATE staff_credentials SET failed_attempts = failed_attempts + 1, locked_until = $2 WHERE user_id = $1;

-- name: ClearSignInFailures :exec
UPDATE staff_credentials SET failed_attempts = 0, locked_until = NULL WHERE user_id = $1;

-- name: SetPendingSecret :exec
UPDATE staff_credentials SET pending_secret = $2 WHERE user_id = $1;

-- name: EnrollTOTP :exec
UPDATE staff_credentials SET totp_secret = pending_secret, pending_secret = NULL WHERE user_id = $1;

-- name: ResetCredentials :exec
UPDATE staff_credentials SET password_hash = $2, totp_secret = NULL, pending_secret = NULL,
    failed_attempts = 0, locked_until = NULL WHERE user_id = $1;

-- name: DisableCredentials :exec
UPDATE staff_credentials SET disabled_at = $2 WHERE user_id = $1;

-- name: GetCredentials :one
SELECT * FROM staff_credentials WHERE user_id = $1;

-- name: InsertSession :exec
INSERT INTO sessions (id, user_id, created_at, expires_at) VALUES ($1, $2, $3, $4);

-- name: GetSession :one
SELECT * FROM sessions WHERE id = $1;

-- name: RevokeSession :exec
UPDATE sessions SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeUserSessions :exec
UPDATE sessions SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL;

-- name: InsertAccountEvent :exec
INSERT INTO account_events (user_id, actor_id, event, details, occurred_at) VALUES ($1, $2, $3, $4, $5);

-- name: SetUserRole :exec
UPDATE users SET role = $2 WHERE id = $1;

-- name: InsertUser :exec
INSERT INTO users (id, role) VALUES ($1, $2);

-- name: StaffAccounts :many
SELECT u.id, u.role, (c.user_id IS NOT NULL)::boolean AS has_credentials, (c.totp_secret IS NOT NULL)::boolean AS mfa_enrolled,
    c.disabled_at, c.locked_until, c.created_at
FROM users u LEFT JOIN staff_credentials c ON c.user_id = u.id
WHERE u.role IN ('reviewer', 'ops_admin', 'finance_compliance', 'support')
ORDER BY u.id;

-- name: InsertAPIKey :exec
INSERT INTO api_keys (id, key_id, user_id, secret_hash, label, created_by, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: APIKeyByKeyID :one
SELECT k.*, u.role FROM api_keys k JOIN users u ON u.id = k.user_id WHERE k.key_id = $1;

-- name: ListAPIKeys :many
SELECT k.id, k.key_id, k.user_id, k.label, k.created_by, k.created_at, k.revoked_at, k.revoked_by
FROM api_keys k ORDER BY k.revoked_at IS NOT NULL, k.created_at DESC;

-- name: RevokeAPIKey :one
UPDATE api_keys SET revoked_at = $2, revoked_by = $3 WHERE id = $1 AND revoked_at IS NULL RETURNING user_id;

-- name: GetAPIKey :one
SELECT id, user_id, revoked_at FROM api_keys WHERE id = $1;
