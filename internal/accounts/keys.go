package accounts

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

// An API key is how the operator's own systems call us: prk_<key_id>_<secret>. Only the
// platform role holds keys; people sign in. The key is shown once, at issue.
const KeyPrefix = auth.APIKeyPrefix

// NewKey asks for a key for one of the operator's systems, named by its user ID. The user is
// created, with the platform role, the first time.
type NewKey struct {
	UserID string `json:"user_id"`
	Label  string `json:"label"`
}

// IssuedKey is a new key. Key is never shown again.
type IssuedKey struct {
	ID        uuid.UUID `json:"id"`
	UserID    string    `json:"user_id"`
	Label     string    `json:"label"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

// KeyInfo is a key as the list shows it: never its secret.
type KeyInfo struct {
	ID        uuid.UUID  `json:"id"`
	Prefix    string     `json:"prefix"` // prk_<key_id>, enough to tell keys apart.
	UserID    string     `json:"user_id"`
	Label     string     `json:"label"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	RevokedBy *string    `json:"revoked_by"`
}

var systemID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// IssueKey creates a key, and the system's user if it's new.
func (e Env) IssueKey(ctx context.Context, n NewKey) (IssuedKey, error) {
	n.UserID, n.Label = strings.TrimSpace(n.UserID), strings.TrimSpace(n.Label)
	var problems []domain.Problem
	if !systemID.MatchString(n.UserID) {
		problems = append(problems, domain.Problem{Field: "user_id", Code: "invalid_user_id",
			Message: "The system's name: 2 to 63 lowercase letters, digits or dashes, e.g. wallet-prod."})
	}
	if n.Label == "" || len(n.Label) > 200 {
		problems = append(problems, domain.Problem{Field: "label", Code: "label_required", Message: "Say what will use this key, e.g. Production wallet."})
	}
	if len(problems) > 0 {
		return IssuedKey{}, domain.Invalid(problems...)
	}
	user, err := store.Optional(e.Q.GetUser(ctx, n.UserID))
	if err != nil {
		return IssuedKey{}, err
	}
	switch {
	case user == nil:
		if err := e.Q.InsertUser(ctx, db.InsertUserParams{ID: n.UserID, Role: domain.RolePlatform}); err != nil {
			return IssuedKey{}, err
		}
		if err := e.record(ctx, n.UserID, "created", map[string]any{"role": domain.RolePlatform}); err != nil {
			return IssuedKey{}, err
		}
	case user.Role != domain.RolePlatform:
		return IssuedKey{}, domain.Conflict(domain.Problem{Field: "user_id", Code: "not_a_system",
			Message: "That user is a person or an internal identity; keys are only for the operator's systems. Use another name."})
	}

	random := make([]byte, 40)
	if _, err := rand.Read(random); err != nil {
		return IssuedKey{}, err
	}
	keyID := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:5])) // 8 characters.
	secret := base64.RawURLEncoding.EncodeToString(random[8:])                                            // 256 bits.
	key := IssuedKey{ID: uuid.New(), UserID: n.UserID, Label: n.Label, Key: KeyPrefix + keyID + "_" + secret, CreatedAt: e.Now}
	err = e.Q.InsertAPIKey(ctx, db.InsertAPIKeyParams{
		ID: key.ID, KeyID: keyID, UserID: n.UserID, SecretHash: auth.HashKeySecret(secret), Label: n.Label, CreatedBy: e.Actor, CreatedAt: e.Now,
	})
	if err != nil {
		return IssuedKey{}, err
	}
	return key, e.record(ctx, n.UserID, "key_issued", map[string]any{"key": KeyPrefix + keyID, "label": n.Label})
}

// RevokeKey ends a key at once: the next request with it is refused.
func (e Env) RevokeKey(ctx context.Context, id uuid.UUID) error {
	userID, err := e.Q.RevokeAPIKey(ctx, db.RevokeAPIKeyParams{ID: id, RevokedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}, RevokedBy: &e.Actor})
	if err != nil {
		key, findErr := store.Optional(e.Q.GetAPIKey(ctx, id))
		switch {
		case findErr != nil:
			return findErr
		case key == nil:
			return domain.NotFound(domain.Problem{Field: "id", Code: "no_such_key", Message: "No such key."})
		case key.RevokedAt.Valid:
			return domain.Conflict(domain.Problem{Field: "id", Code: "already_revoked", Message: "That key is already revoked."})
		}
		return err
	}
	return e.record(ctx, userID, "key_revoked", map[string]any{"key_id": id})
}

// Keys lists every key, live first.
func Keys(ctx context.Context, q *db.Queries) ([]KeyInfo, error) {
	rows, err := q.ListAPIKeys(ctx)
	out := make([]KeyInfo, 0, len(rows))
	for _, r := range rows {
		k := KeyInfo{ID: r.ID, Prefix: KeyPrefix + r.KeyID, UserID: r.UserID, Label: r.Label, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, RevokedBy: r.RevokedBy}
		if r.RevokedAt.Valid {
			t := r.RevokedAt.Time
			k.RevokedAt = &t
		}
		out = append(out, k)
	}
	return out, err
}
