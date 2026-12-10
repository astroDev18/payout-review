package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"payoutreview/internal/db"
	"payoutreview/internal/domain"
)

const (
	Issuer   = "identity.example.test"
	Audience = "payout-review-api"
)

// Caller is who is calling, resolved against our own user directory.
type Caller struct {
	UserID     string
	Role       domain.Role
	CustomerID *string
	Session    *uuid.UUID // The sign-in session, for tokens from sign-in.
}

type claims struct {
	Role domain.Role `json:"role"`
	// Set on tokens from sign-in: the session it belongs to, checked on every request so signing
	// out, disabling or resetting an account ends it at once.
	Session string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

// IssueSessionToken is a token from sign-in, tied to a revocable session.
func IssueSessionToken(secret []byte, userID string, role domain.Role, session uuid.UUID, lifetime time.Duration, now time.Time) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Role:    role,
		Session: session.String(),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: userID, Issuer: Issuer, Audience: jwt.ClaimStrings{Audience},
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(lifetime)),
		},
	})
	return token.SignedString(secret)
}

var ErrInvalidToken = errors.New("invalid token")

// IssueToken stands in for the identity service in local runs and tests.
func IssueToken(
	secret []byte,
	userID string,
	role domain.Role,
	lifetime time.Duration,
	now time.Time,
) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			Issuer:    Issuer,
			Audience:  jwt.ClaimStrings{Audience},
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(lifetime)),
		},
	})
	return token.SignedString(secret)
}

// APIKeyPrefix starts every API key: prk_<key_id>_<secret>.
const APIKeyPrefix = "prk_"

// HashKeySecret is how a key's secret is stored and compared.
func HashKeySecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// authenticateKey checks an API key: known, not revoked, the secret's hash matching, and held by
// one of the operator's systems. Every failure is the same invalid token.
func authenticateKey(ctx context.Context, q *db.Queries, raw string) (Caller, error) {
	keyID, secret, ok := strings.Cut(strings.TrimPrefix(raw, APIKeyPrefix), "_")
	if !ok || keyID == "" || secret == "" || len(keyID) > 16 {
		return Caller{}, ErrInvalidToken
	}
	key, err := q.APIKeyByKeyID(ctx, keyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Caller{}, ErrInvalidToken
	}
	if err != nil {
		return Caller{}, fmt.Errorf("look up key: %w", err)
	}
	if subtle.ConstantTimeCompare(HashKeySecret(secret), key.SecretHash) != 1 || key.RevokedAt.Valid || key.Role != domain.RolePlatform {
		return Caller{}, ErrInvalidToken
	}
	return Caller{UserID: key.UserID, Role: key.Role}, nil
}

// Authenticate verifies the token, then checks the user still exists with the same role.
// now is the server's clock (the database's), so a session ends when its row says it does.
// An API key (prk_...) is checked against its stored hash instead.
func Authenticate(ctx context.Context, q *db.Queries, secret []byte, raw string, now time.Time) (Caller, error) {
	if strings.HasPrefix(raw, APIKeyPrefix) {
		return authenticateKey(ctx, q, raw)
	}
	var parsed claims
	_, err := jwt.ParseWithClaims(raw, &parsed, func(*jwt.Token) (any, error) { return secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(Issuer),
		jwt.WithAudience(Audience),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(func() time.Time { return now }),
	)
	if err != nil || parsed.Subject == "" {
		return Caller{}, ErrInvalidToken
	}
	user, err := q.GetUser(ctx, parsed.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return Caller{}, ErrInvalidToken
	}
	if err != nil {
		return Caller{}, fmt.Errorf("look up user %s: %w", parsed.Subject, err)
	}
	if user.Role != parsed.Role {
		return Caller{}, ErrInvalidToken
	}
	caller := Caller{UserID: user.ID, Role: user.Role, CustomerID: user.CustomerID}
	if parsed.Session != "" {
		id, err := uuid.Parse(parsed.Session)
		if err != nil {
			return Caller{}, ErrInvalidToken
		}
		session, err := q.GetSession(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (session.RevokedAt.Valid || session.UserID != user.ID || !now.Before(session.ExpiresAt))) {
			return Caller{}, ErrInvalidToken
		}
		if err != nil {
			return Caller{}, fmt.Errorf("look up session: %w", err)
		}
		caller.Session = &id
	}
	return caller, nil
}
