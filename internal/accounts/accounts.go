// Package accounts is sign-in for a pilot: per-user passwords with TOTP MFA, sessions that
// expire and can be revoked, and staff accounts the operator's admin creates, re-roles and
// disables. Every change and every sign-in outcome is recorded.
package accounts

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/crypto/bcrypt"

	"payoutreview/internal/auth"
	"payoutreview/internal/db"
	"payoutreview/internal/domain"
	"payoutreview/internal/store"
)

const (
	SessionLifetime = 8 * time.Hour // A working day; then sign in again.
	MaxFailures     = 5             // Wrong passwords or codes before the account locks.
	LockFor         = 15 * time.Minute
	MinPassword     = 12
	Issuer          = "Payout Review"
	bcryptCost      = 12
)

// StaffRoles are the roles an admin assigns. Customer, system and agent identities aren't staff.
var StaffRoles = []domain.Role{domain.RoleReviewer, domain.RoleOpsAdmin, domain.RoleFinanceCompliance, domain.RoleSupport}

// Env is what an account action needs.
type Env struct {
	Q           *db.Queries
	Now         time.Time
	TokenSecret []byte
	Actor       string // Who acts: the admin, or the user signing in.
}

func (e Env) record(ctx context.Context, userID, event string, details map[string]any) error {
	raw, _ := json.Marshal(details)
	return e.Q.InsertAccountEvent(ctx, db.InsertAccountEventParams{UserID: userID, ActorID: e.Actor, Event: event, Details: raw, OccurredAt: e.Now})
}

// SignIn is a sign-in attempt: the user, their password, and their current code once enrolled.
type SignIn struct {
	UserID   string `json:"user_id"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

// Session is a successful sign-in: the token to send, and when it ends.
type Session struct {
	Token     string      `json:"token"`
	ExpiresAt time.Time   `json:"expires_at"`
	UserID    string      `json:"user_id"`
	Role      domain.Role `json:"role"`
}

// Outcome is what a sign-in did: a session, or the MFA enrolment the user must finish first.
type Outcome struct {
	Session *Session   `json:"session"`
	Enroll  *Enrolment `json:"enroll"`
}

// Enrolment is the secret to add to an authenticator app, then confirm with a code.
type Enrolment struct {
	Secret string `json:"secret"`
	URI    string `json:"otpauth_uri"`
}

// The one answer for every wrong user, password, code, or locked or disabled account, so a
// sign-in never says which part was wrong.
var errSignIn = domain.NotAuthenticated(domain.Problem{Field: "credentials", Code: "sign_in_failed",
	Message: "That didn't work. Check your details and code; after 5 tries the account locks for 15 minutes."})

// Authenticate checks a sign-in. A first sign-in with the right password returns an MFA secret to
// enrol; the next, with a code from it, enrols and starts a session.
func (e Env) Authenticate(ctx context.Context, s SignIn) (Outcome, error) {
	creds, err := store.Optional(e.Q.GetCredentialsForUpdate(ctx, strings.TrimSpace(s.UserID)))
	if err != nil {
		return Outcome{}, err
	}
	if creds == nil {
		_ = bcrypt.CompareHashAndPassword([]byte("$2a$12$000000000000000000000uGiBnbcGAp2T/IpzMuZJQtt0Q8yyMFHu"), []byte(s.Password)) // Same time either way.
		return Outcome{}, errSignIn
	}
	e.Actor = creds.UserID
	if creds.DisabledAt.Valid || (creds.LockedUntil.Valid && e.Now.Before(creds.LockedUntil.Time)) {
		return Outcome{}, errSignIn
	}
	fail := func(why string) (Outcome, error) {
		lock := pgtype.Timestamptz{}
		if creds.FailedAttempts+1 >= MaxFailures {
			lock = pgtype.Timestamptz{Time: e.Now.Add(LockFor), Valid: true}
		}
		if err := e.Q.RecordSignInFailure(ctx, db.RecordSignInFailureParams{UserID: creds.UserID, LockedUntil: lock}); err != nil {
			return Outcome{}, err
		}
		if err := e.record(ctx, creds.UserID, "sign_in_failed", map[string]any{"why": why}); err != nil {
			return Outcome{}, err
		}
		if lock.Valid {
			if err := e.record(ctx, creds.UserID, "locked", map[string]any{"until": lock.Time}); err != nil {
				return Outcome{}, err
			}
		}
		return Outcome{}, errSignIn
	}
	if bcrypt.CompareHashAndPassword([]byte(creds.PasswordHash), []byte(s.Password)) != nil {
		return fail("password")
	}
	switch {
	case creds.TotpSecret == nil && creds.PendingSecret == nil, creds.TotpSecret == nil && strings.TrimSpace(s.Code) == "":
		// Right password, no MFA yet: offer a secret to enrol.
		secret, err := NewSecret()
		if err != nil {
			return Outcome{}, err
		}
		if err := e.Q.SetPendingSecret(ctx, db.SetPendingSecretParams{UserID: creds.UserID, PendingSecret: &secret}); err != nil {
			return Outcome{}, err
		}
		return Outcome{Enroll: &Enrolment{Secret: secret, URI: OTPAuthURI(Issuer, creds.UserID, secret)}}, nil
	case creds.TotpSecret == nil:
		if !ValidCode(*creds.PendingSecret, s.Code, e.Now) {
			return fail("enrolment code")
		}
		if err := e.Q.EnrollTOTP(ctx, creds.UserID); err != nil {
			return Outcome{}, err
		}
		if err := e.record(ctx, creds.UserID, "mfa_enrolled", nil); err != nil {
			return Outcome{}, err
		}
	case !ValidCode(*creds.TotpSecret, s.Code, e.Now):
		return fail("code")
	}
	if err := e.Q.ClearSignInFailures(ctx, creds.UserID); err != nil {
		return Outcome{}, err
	}
	session, err := e.startSession(ctx, creds.UserID)
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Session: session}, e.record(ctx, creds.UserID, "signed_in", nil)
}

func (e Env) startSession(ctx context.Context, userID string) (*Session, error) {
	user, err := e.Q.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	id := uuid.New()
	expires := e.Now.Add(SessionLifetime)
	if err := e.Q.InsertSession(ctx, db.InsertSessionParams{ID: id, UserID: userID, CreatedAt: e.Now, ExpiresAt: expires}); err != nil {
		return nil, err
	}
	token, err := auth.IssueSessionToken(e.TokenSecret, userID, user.Role, id, SessionLifetime, e.Now)
	if err != nil {
		return nil, err
	}
	return &Session{Token: token, ExpiresAt: expires, UserID: userID, Role: user.Role}, nil
}

// SignOut revokes the caller's session.
func (e Env) SignOut(ctx context.Context, sessionID uuid.UUID) error {
	if err := e.Q.RevokeSession(ctx, db.RevokeSessionParams{ID: sessionID, RevokedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}}); err != nil {
		return err
	}
	return e.record(ctx, e.Actor, "signed_out", nil)
}

// NewAccount is a staff member the operator's admin adds, with a temporary password they sign in
// with once to enrol MFA.
type NewAccount struct {
	UserID   string      `json:"user_id"`
	Role     domain.Role `json:"role"`
	Password string      `json:"password"`
}

func validPassword(p string) *domain.Problem {
	if utf8.RuneCountInString(p) < MinPassword || len(p) > 72 {
		return &domain.Problem{Field: "password", Code: "weak_password", Message: "At least 12 characters (up to 72 bytes)."}
	}
	return nil
}

func isStaff(r domain.Role) bool {
	for _, s := range StaffRoles {
		if s == r {
			return true
		}
	}
	return false
}

// Create adds a staff account.
func (e Env) Create(ctx context.Context, n NewAccount) error {
	n.UserID = strings.TrimSpace(n.UserID)
	var problems []domain.Problem
	if n.UserID == "" || len(n.UserID) > 64 || strings.ContainsAny(n.UserID, " \t/") {
		problems = append(problems, domain.Problem{Field: "user_id", Code: "invalid_user_id", Message: "Up to 64 characters, no spaces or slashes, e.g. jane.doe."})
	}
	if !isStaff(n.Role) {
		problems = append(problems, domain.Problem{Field: "role", Code: "invalid_role", Message: "reviewer, ops_admin, finance_compliance or support."})
	}
	if p := validPassword(n.Password); p != nil {
		problems = append(problems, *p)
	}
	if len(problems) > 0 {
		return domain.Invalid(problems...)
	}
	if existing, err := store.Optional(e.Q.GetUser(ctx, n.UserID)); err != nil || existing != nil {
		if err != nil {
			return err
		}
		return domain.Conflict(domain.Problem{Field: "user_id", Code: "user_exists", Message: "That user already exists."})
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(n.Password), bcryptCost)
	if err != nil {
		return err
	}
	if err := e.Q.InsertUser(ctx, db.InsertUserParams{ID: n.UserID, Role: n.Role}); err != nil {
		return err
	}
	if err := e.Q.InsertCredentials(ctx, db.InsertCredentialsParams{UserID: n.UserID, PasswordHash: string(hash), CreatedAt: e.Now}); err != nil {
		return err
	}
	return e.record(ctx, n.UserID, "created", map[string]any{"role": n.Role})
}

// RoleChange moves a staff member to another staff role, with the reason.
type RoleChange struct {
	Role domain.Role `json:"role"`
	Note string      `json:"note"`
}

// ChangeRole re-roles a staff member. Their tokens carry the old role and stop working at once.
func (e Env) ChangeRole(ctx context.Context, userID string, c RoleChange) error {
	if !isStaff(c.Role) || strings.TrimSpace(c.Note) == "" {
		return domain.Invalid(domain.Problem{Field: "role", Code: "invalid_role_change", Message: "A staff role and a note saying why."})
	}
	user, err := store.Optional(e.Q.GetUser(ctx, userID))
	if err != nil {
		return err
	}
	if user == nil || !isStaff(user.Role) {
		return domain.NotFound(domain.Problem{Field: "user_id", Code: "not_staff", Message: "No staff account with that ID."})
	}
	if userID == e.Actor {
		return domain.Forbidden(domain.Problem{Field: "user_id", Code: "own_account", Message: "Ask another admin to change your own role."})
	}
	// The record first: the database refuses a role change without one.
	if err := e.record(ctx, userID, "role_changed", map[string]any{"from": user.Role, "to": c.Role, "note": c.Note}); err != nil {
		return err
	}
	return e.Q.SetUserRole(ctx, db.SetUserRoleParams{ID: userID, Role: c.Role})
}

// Disable stops an account signing in and ends its sessions.
func (e Env) Disable(ctx context.Context, userID, note string) error {
	if strings.TrimSpace(note) == "" {
		return domain.Invalid(domain.Problem{Field: "note", Code: "note_required", Message: "Say why."})
	}
	if userID == e.Actor {
		return domain.Forbidden(domain.Problem{Field: "user_id", Code: "own_account", Message: "Ask another admin to disable your own account."})
	}
	now := pgtype.Timestamptz{Time: e.Now, Valid: true}
	if err := e.Q.DisableCredentials(ctx, db.DisableCredentialsParams{UserID: userID, DisabledAt: now}); err != nil {
		return err
	}
	if err := e.Q.RevokeUserSessions(ctx, db.RevokeUserSessionsParams{UserID: userID, RevokedAt: now}); err != nil {
		return err
	}
	return e.record(ctx, userID, "disabled", map[string]any{"note": note})
}

// Reset gives an account a new temporary password and clears its MFA, so it enrols again.
func (e Env) Reset(ctx context.Context, userID, password string) error {
	if p := validPassword(password); p != nil {
		return domain.Invalid(*p)
	}
	creds, err := store.Optional(e.Q.GetCredentials(ctx, userID))
	if err != nil {
		return err
	}
	if creds == nil {
		return domain.NotFound(domain.Problem{Field: "user_id", Code: "no_credentials", Message: "That account has no sign-in."})
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return err
	}
	if err := e.Q.ResetCredentials(ctx, db.ResetCredentialsParams{UserID: userID, PasswordHash: string(hash)}); err != nil {
		return err
	}
	if err := e.Q.RevokeUserSessions(ctx, db.RevokeUserSessionsParams{UserID: userID, RevokedAt: pgtype.Timestamptz{Time: e.Now, Valid: true}}); err != nil {
		return err
	}
	return e.record(ctx, userID, "credentials_reset", nil)
}
