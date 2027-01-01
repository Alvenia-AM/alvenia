// SPDX-License-Identifier: EUPL-1.2

// Package auth authenticates users by password or token and authorizes their
// access to repositories.
//
// Clients send credentials with HTTP Basic, the scheme every package manager
// supports, as a Bearer token, as a token alone, the header Cargo sends, or as
// the API key dotnet nuget push sends.
// A Basic password starting with the token
// prefix is read as a token of that user, so a CI job can put a revocable token
// where its tool expects a password.
//
// An administrator may do anything. Another user reads or writes a repository
// only through a permission on that very repository (write implies read); a
// permission on a group covers what is read through it. An anonymous request may
// only read a repository open to anonymous reads.
//
// Passwords are hashed with argon2id, whose cost is paid once per credential:
// a successful check is remembered for a few minutes, keyed by the stored hash,
// so a build downloading hundreds of files does not hash hundreds of times and a
// password change invalidates the cache at once.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// TokenPrefix starts every token, so a token pasted as a password is recognised.
const TokenPrefix = "alv_"

// SessionCookie carries the session token of the web interface.
const SessionCookie = "alvenia_session"

// SessionTTL is how long a web session lasts.
const SessionTTL = 12 * time.Hour

// verifiedTTL bounds how long a checked password is trusted without hashing it again.
const verifiedTTL = 5 * time.Minute

// Permission is what a user may do on a repository.
type Permission string

const (
	// Read allows downloads.
	Read Permission = "read"
	// Write allows downloads, uploads and deletions.
	Write Permission = "write"
)

// Permissions are the permissions that may be granted, weakest first.
var Permissions = []Permission{Read, Write}

// Credential is what a caller authenticated with.
type Credential string

const (
	// ByPassword is the user's password.
	ByPassword Credential = "password"
	// BySession is the token of a web session, opened by signing in with the password.
	BySession Credential = "session"
	// ByToken is a token the user issued for a client.
	ByToken Credential = "token"
	// ByScopedToken is a short-lived token of one repository, which a client hands a storage service.
	ByScopedToken Credential = "scoped token"
)

// Principal is the authenticated caller; the zero value is anonymous.
type Principal struct {
	UserID   int64
	Username string
	// PlatformAdmin administers the instance: organizations and accounts. It opens no repository, and a token
	// never carries it.
	PlatformAdmin bool
	// Via is empty for an anonymous caller.
	Via Credential
	// OrganizationID limits a caller authenticated by a token to that organization and those below it;
	// it is zero for a password or a web session.
	OrganizationID int64
	// Disabled is true for an account a platform administrator disabled, which nothing authenticates.
	Disabled bool
	// Locale is the language the user chose for the web interface, empty when they chose none.
	Locale string
	// Scope, for a scoped token, is the one repository it reaches, and whether it may write there.
	Scope      int64
	ScopeWrite bool
}

// Service authenticates requests against the users and tokens of the database.
type Service struct {
	pool *pgxpool.Pool
	keys *seal.Keyring
	now  func() time.Time

	mu       sync.Mutex
	verified map[[32]byte]time.Time
}

var (
	_ core.Authorizer = (*Service)(nil)
	// SignedURL hands out a plain address when the Authorizer signs none: this one does.
	_ core.URLSigner = (*Service)(nil)
)

// New reads users from a migrated database; keys open their sealed names.
func New(
	pool *pgxpool.Pool,
	keys *seal.Keyring,
) *Service {
	return &Service{pool: pool, keys: keys, now: time.Now, verified: map[[32]byte]time.Time{}}
}

// CreateUser adds a user with a password, administrator of the platform when admin is set, and returns its id.
func (s *Service) CreateUser(
	ctx context.Context,
	username string,
	password string,
	admin bool,
) (int64, error) {
	hash, err := validatedHash(username, password)
	if err != nil {
		return 0, err
	}
	return s.createUser(ctx, s.pool, username, hash, admin)
}

// validatedHash checks that a new user has a name and a password, and returns the hash of the password.
func validatedHash(
	username string,
	password string,
) (string, error) {
	if username == "" || password == "" {
		return "", errors.New("username and password are required")
	}
	return HashPassword(password)
}

// administratorLock is the advisory lock key taken by each run of CreateAdministrator, one at a time: two runs with
// ifNone, as two replicas of a Job, cannot both find the platform without an administrator.
const administratorLock = 0x61646d6e // "admn"

// CreateAdministrator adds a platform administrator who administers the organization org too, in one transaction
// so that no failure leaves one without the other, and returns its id and true. With ifNone, it adds nothing while
// a platform administrator exists, whatever their name, and returns false.
func (s *Service) CreateAdministrator(
	ctx context.Context,
	username string,
	password string,
	org int64,
	ifNone bool,
) (int64, bool, error) {
	// Hashed before the lock, which it would hold for the time of the hash.
	hash, err := validatedHash(username, password)
	if err != nil {
		return 0, false, err
	}
	var id int64
	created := false
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, administratorLock); err != nil {
			return fmt.Errorf("lock the creation of administrators: %w", err)
		}
		if ifNone {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE platform_admin)`).Scan(&exists); err != nil {
				return fmt.Errorf("read the platform administrators: %w", err)
			}
			if exists {
				return nil
			}
		}
		newID, createErr := s.createUser(ctx, tx, username, hash, true)
		if createErr != nil {
			return createErr
		}
		id = newID
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, organization_id, role) VALUES ($1, $2, $3)`, id, org, meta.OrgAdmin); err != nil {
			return fmt.Errorf("make user %d administrator of organization %d: %w", id, org, err)
		}
		created = true
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return id, created, nil
}

// querier is a pool or a transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// createUser adds a user of password hash through q, administrator of the platform when admin is set, and returns
// its id.
func (s *Service) createUser(
	ctx context.Context,
	q querier,
	username string,
	hash string,
	admin bool,
) (int64, error) {
	row, err := meta.SealNewUser(ctx, q, s.keys, username)
	if err != nil {
		return 0, err
	}
	// While a new index key is being rolled out, the name may be indexed under an older one: Taken covers both.
	tag, err := q.Exec(ctx, `INSERT INTO users (`+meta.UserNameInsertColumns+`, password_hash, platform_admin)
		OVERRIDING SYSTEM VALUE SELECT $1, $2, $3, $4, $5, $6, $7, $8
		WHERE NOT EXISTS (SELECT 1 FROM users WHERE username_index = ANY($9))`, append(row.Values(), hash, admin, row.Taken)...)
	if err != nil {
		return 0, fmt.Errorf("create a user: %w", meta.Conflict(err))
	}
	if tag.RowsAffected() == 0 {
		return 0, fmt.Errorf("create a user: %w", i18n.NewError(meta.ErrConflict, "refusal.user.name-taken"))
	}
	return row.ID, nil
}

func hashToken(
	token string,
) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TokenKind tells a token a user issued from the token of a web session.
type TokenKind string

const (
	// UserToken is issued by its user, for a client.
	UserToken TokenKind = "token"
	// SessionToken is opened by a sign-in to the web interface.
	SessionToken TokenKind = "session"
)

// Token describes an issued token, never its value.
type Token struct {
	Name string
	// Organization is the slug of the organization the token reaches, with those below it.
	Organization string
	CreatedAt    time.Time
	ExpiresAt    *time.Time
}

// CreateToken issues a named token for a user, reaching the organization orgID and those below it; only its
// hash is stored, so the returned value is shown once.
func (s *Service) CreateToken(
	ctx context.Context,
	userID int64,
	orgID int64,
	name string,
	expiresAt *time.Time,
) (string, error) {
	return s.createToken(ctx, userID, orgID, name, UserToken, expiresAt)
}

func (s *Service) createToken(
	ctx context.Context,
	userID int64,
	orgID int64,
	name string,
	kind TokenKind,
	expiresAt *time.Time,
) (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("token secret: %w", err)
	}
	token := TokenPrefix + base64.RawURLEncoding.EncodeToString(secret)
	_, err := s.pool.Exec(ctx, `INSERT INTO tokens (user_id, organization_id, name, kind, token_hash, expires_at)
		VALUES ($1, nullif($2::bigint, 0), $3, $4, $5, $6)`, userID, orgID, name, kind, hashToken(token), expiresAt)
	if err != nil {
		return "", fmt.Errorf("create token %s: %w", name, meta.Conflict(err))
	}
	return token, nil
}

// Tokens lists the unexpired tokens a user issued, by name; web sessions are not listed.
func (s *Service) Tokens(
	ctx context.Context,
	userID int64,
) ([]Token, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.name, o.slug, t.created_at, t.expires_at FROM tokens t JOIN organizations o ON o.id = t.organization_id
		WHERE t.user_id = $1 AND t.kind = $2 AND (t.expires_at IS NULL OR t.expires_at > now()) ORDER BY t.name`, userID, UserToken)
	if err != nil {
		return nil, fmt.Errorf("list tokens of user %d: %w", userID, err)
	}
	tokens, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Token, error) {
		var t Token
		err := row.Scan(&t.Name, &t.Organization, &t.CreatedAt, &t.ExpiresAt)
		return t, err
	})
	if err != nil {
		return nil, fmt.Errorf("list tokens of user %d: %w", userID, err)
	}
	return tokens, nil
}

// RevokeToken deletes a token the user issued, or returns meta.ErrNotFound; it never ends a web session.
func (s *Service) RevokeToken(
	ctx context.Context,
	userID int64,
	name string,
) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM tokens WHERE user_id = $1 AND name = $2 AND kind = $3`, userID, name, UserToken)
	if err != nil {
		return fmt.Errorf("revoke token %s: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("token %s: %w", name, meta.ErrNotFound)
	}
	return nil
}

// Grant sets the permission of a user on a repository, replacing the previous one.
func (s *Service) Grant(
	ctx context.Context,
	userID int64,
	repositoryID int64,
	p Permission,
) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO repository_permissions (user_id, repository_id, permission) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, repository_id) DO UPDATE SET permission = EXCLUDED.permission`, userID, repositoryID, p)
	if err != nil {
		return fmt.Errorf("grant %s on repository %d to user %d: %w", p, repositoryID, userID, meta.Conflict(err))
	}
	return nil
}

// Revoke removes the permission of a user on a repository; revoking a missing one is not an error.
func (s *Service) Revoke(
	ctx context.Context,
	userID int64,
	repositoryID int64,
) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM repository_permissions WHERE user_id = $1 AND repository_id = $2`, userID, repositoryID)
	if err != nil {
		return fmt.Errorf("revoke permission on repository %d of user %d: %w", repositoryID, userID, err)
	}
	return nil
}

// UserPermission is the permission one user holds on a repository.
type UserPermission struct {
	Username   string
	Permission Permission
}

// Permissions lists the users holding a permission on a repository, by name.
func (s *Service) Permissions(
	ctx context.Context,
	repositoryID int64,
) ([]UserPermission, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+meta.UserNameColumns+`, p.permission FROM repository_permissions p JOIN users u ON u.id = p.user_id
		WHERE p.repository_id = $1`, repositoryID)
	if err != nil {
		return nil, fmt.Errorf("list permissions on repository %d: %w", repositoryID, err)
	}
	perms, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UserPermission, error) {
		var p UserPermission
		var name meta.SealedUserName
		if err := row.Scan(append(name.Targets(), &p.Permission)...); err != nil {
			return UserPermission{}, err
		}
		var err error
		p.Username, err = name.Open(s.keys)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("list permissions on repository %d: %w", repositoryID, err)
	}
	// Names are sealed: they are sorted once opened.
	slices.SortFunc(perms, func(a, b UserPermission) int {
		return strings.Compare(a.Username, b.Username)
	})
	return perms, nil
}

// Permission returns the permission of a user on a repository, or meta.ErrNotFound when they hold none.
func (s *Service) Permission(
	ctx context.Context,
	userID int64,
	repositoryID int64,
) (Permission, error) {
	var p Permission
	err := s.pool.QueryRow(ctx, `SELECT permission FROM repository_permissions WHERE user_id = $1 AND repository_id = $2`,
		userID, repositoryID).Scan(&p)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("permission of user %d on repository %d: %w", userID, repositoryID, meta.ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("read permission of user %d on repository %d: %w", userID, repositoryID, err)
	}
	return p, nil
}

// UpdateUser sets whether a user is an administrator, when password is given replaces it and ends their web
// sessions, and when disabled is given disables or enables the account. The last active platform administrator
// can be neither demoted nor disabled.
func (s *Service) UpdateUser(
	ctx context.Context,
	userID int64,
	admin bool,
	password *string,
	disabled *bool,
) error {
	var hash *string
	if password != nil {
		h, err := HashPassword(*password)
		if err != nil {
			return err
		}
		hash = &h
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if !admin || (disabled != nil && *disabled) {
			if err := keepAnAdministrator(ctx, tx, userID); err != nil {
				return err
			}
		}
		// A disabled account keeps the date it was first disabled.
		tag, err := tx.Exec(ctx, `UPDATE users SET platform_admin = $2, password_hash = coalesce($3, password_hash),
			disabled_at = CASE WHEN $4::boolean IS NULL THEN disabled_at WHEN $4 THEN coalesce(disabled_at, now()) END WHERE id = $1`,
			userID, admin, hash, disabled)
		if err != nil {
			return fmt.Errorf("update user %d: %w", userID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("user %d: %w", userID, meta.ErrNotFound)
		}
		if hash == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tokens WHERE user_id = $1 AND kind = $2`, userID, SessionToken); err != nil {
			return fmt.Errorf("end the sessions of user %d: %w", userID, err)
		}
		return nil
	})
}

// DeleteUser removes a user with their tokens and permissions; the last active platform administrator cannot be
// deleted.
func (s *Service) DeleteUser(
	ctx context.Context,
	userID int64,
) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := keepAnAdministrator(ctx, tx, userID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
		if err != nil {
			return fmt.Errorf("delete user %d: %w", userID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("user %d: %w", userID, meta.ErrNotFound)
		}
		return nil
	})
}

// keepAnAdministrator refuses when userID is the only active administrator left. It locks the active
// administrators' rows, in a stable order so that two transactions wait for each other rather than deadlock, and
// cannot both remove the last two.
func keepAnAdministrator(
	ctx context.Context,
	tx pgx.Tx,
	userID int64,
) error {
	rows, err := tx.Query(ctx, `SELECT id FROM users WHERE platform_admin AND disabled_at IS NULL ORDER BY id FOR UPDATE`)
	if err != nil {
		return fmt.Errorf("lock the administrators: %w", err)
	}
	admins, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("lock the administrators: %w", err)
	}
	if len(admins) == 1 && admins[0] == userID {
		return i18n.NewError(meta.ErrConflict, "refusal.user.last-administrator")
	}
	return nil
}

// SetLocale keeps the language a user chose for the web interface.
func (s *Service) SetLocale(
	ctx context.Context,
	userID int64,
	locale string,
) error {
	if _, err := s.pool.Exec(ctx, `UPDATE users SET locale = $2 WHERE id = $1`, userID, locale); err != nil {
		return fmt.Errorf("set the language of user %d: %w", userID, err)
	}
	return nil
}

// Users lists the users by name.
func (s *Service) Users(
	ctx context.Context,
) ([]Principal, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+meta.UserNameColumns+`, u.platform_admin, u.disabled_at IS NOT NULL FROM users u`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Principal, error) {
		var p Principal
		var name meta.SealedUserName
		if err := row.Scan(append(name.Targets(), &p.PlatformAdmin, &p.Disabled)...); err != nil {
			return Principal{}, err
		}
		var err error
		p.UserID = name.ID
		p.Username, err = name.Open(s.keys)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	// Names are sealed: they are sorted once opened.
	slices.SortFunc(users, func(a, b Principal) int {
		return strings.Compare(a.Username, b.Username)
	})
	return users, nil
}

// UserByName returns a user, or meta.ErrNotFound; the name is found by its blind index.
func (s *Service) UserByName(
	ctx context.Context,
	username string,
) (Principal, error) {
	p := Principal{Username: username}
	err := s.pool.QueryRow(ctx, `SELECT id, platform_admin, disabled_at IS NOT NULL FROM users WHERE username_index = ANY($1)`, meta.UsernameIndexes(s.keys, username)).
		Scan(&p.UserID, &p.PlatformAdmin, &p.Disabled)
	// The name stays out of the errors, which reach the logs.
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, fmt.Errorf("user: %w", meta.ErrNotFound)
	}
	if err != nil {
		return Principal{}, fmt.Errorf("read a user: %w", err)
	}
	return p, nil
}

// PurgeExpiredTokens deletes the tokens past their expiry, web sessions included, and returns how many.
func (s *Service) PurgeExpiredTokens(
	ctx context.Context,
) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM tokens WHERE expires_at <= now()`)
	if err != nil {
		return 0, fmt.Errorf("purge expired tokens: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Authenticate returns the caller of r: anonymous without credentials, core.ErrUnauthenticated when they are wrong.
// A scoped token is refused: it reaches its repository alone, through Authorize, never the API nor the pages.
func (s *Service) Authenticate(
	r *http.Request,
) (Principal, error) {
	p, err := s.authenticate(r)
	if err == nil && p.Via == ByScopedToken {
		return Principal{}, fmt.Errorf("a scoped token outside its repository: %w", core.ErrUnauthenticated)
	}
	return p, err
}

// authenticate returns the caller of r, a scoped token's included.
func (s *Service) authenticate(
	r *http.Request,
) (Principal, error) {
	ctx := r.Context()
	if username, password, ok := r.BasicAuth(); ok {
		if strings.HasPrefix(password, TokenPrefix) {
			p, err := s.byToken(ctx, password)
			if err == nil && p.Username != username {
				return Principal{}, fmt.Errorf("token of another user: %w", core.ErrUnauthenticated)
			}
			return p, err
		}
		return s.byPassword(ctx, username, password)
	}
	header := r.Header.Get("Authorization")
	if token, ok := strings.CutPrefix(header, "Bearer "); ok {
		if strings.HasPrefix(token, ScopedPrefix) {
			return s.byScopedToken(ctx, token)
		}
		return s.byToken(ctx, token)
	}
	// Cargo sends its token as the whole header, without a scheme.
	if strings.HasPrefix(header, TokenPrefix) {
		return s.byToken(ctx, header)
	}
	// dotnet nuget push sends its API key in a header of its own.
	if key := r.Header.Get("X-NuGet-ApiKey"); strings.HasPrefix(key, TokenPrefix) {
		return s.byToken(ctx, key)
	}
	if c, err := r.Cookie(SessionCookie); err == nil {
		return s.byToken(ctx, c.Value)
	}
	return Principal{}, nil
}

// Login checks a password and opens a web session: a token expiring after SessionTTL.
func (s *Service) Login(
	ctx context.Context,
	username string,
	password string,
) (string, error) {
	p, err := s.byPassword(ctx, username, password)
	if err != nil {
		return "", err
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("session name: %w", err)
	}
	expires := s.now().Add(SessionTTL)
	return s.createToken(ctx, p.UserID, 0, "session-"+hex.EncodeToString(suffix), SessionToken, &expires)
}

// Logout ends a web session by deleting its token; an unknown token is not an error.
func (s *Service) Logout(
	ctx context.Context,
	token string,
) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM tokens WHERE token_hash = $1`, hashToken(token)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *Service) byToken(
	ctx context.Context,
	token string,
) (Principal, error) {
	var p Principal
	var kind TokenKind
	var name meta.SealedUserName
	// A token limited to an organization never carries the platform administrator's right.
	err := s.pool.QueryRow(ctx, `SELECT `+meta.UserNameColumns+`, u.platform_admin AND t.organization_id IS NULL, t.kind, coalesce(t.organization_id, 0),
			coalesce(u.locale, '')
		FROM tokens t JOIN users u ON u.id = t.user_id
		WHERE t.token_hash = $1 AND (t.expires_at IS NULL OR t.expires_at > now()) AND u.disabled_at IS NULL`, hashToken(token)).
		Scan(append(name.Targets(), &p.PlatformAdmin, &kind, &p.OrganizationID, &p.Locale)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, fmt.Errorf("unknown or expired token: %w", core.ErrUnauthenticated)
	}
	if err != nil {
		return Principal{}, fmt.Errorf("read token: %w", err)
	}
	p.UserID = name.ID
	if p.Username, err = name.Open(s.keys); err != nil {
		return Principal{}, err
	}
	switch kind {
	case UserToken:
		p.Via = ByToken
	case SessionToken:
		p.Via = BySession
	default:
		return Principal{}, fmt.Errorf("token of unknown kind %q: %w", kind, core.ErrUnauthenticated)
	}
	return p, nil
}

func (s *Service) byPassword(
	ctx context.Context,
	username string,
	password string,
) (Principal, error) {
	p := Principal{Via: ByPassword, Username: username}
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT id, platform_admin, password_hash, coalesce(locale, '') FROM users WHERE username_index = ANY($1) AND disabled_at IS NULL`,
		meta.UsernameIndexes(s.keys, username)).Scan(&p.UserID, &p.PlatformAdmin, &hash, &p.Locale)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, fmt.Errorf("unknown user: %w", core.ErrUnauthenticated)
	}
	if err != nil {
		return Principal{}, fmt.Errorf("read a user: %w", err)
	}
	key := sha256.Sum256([]byte(hash + "\x00" + password))
	if s.recentlyVerified(key) {
		return p, nil
	}
	ok, err := verifyPassword(hash, password)
	if err != nil {
		return Principal{}, fmt.Errorf("password of user %d: %w", p.UserID, err)
	}
	if !ok {
		return Principal{}, fmt.Errorf("wrong password for user %d: %w", p.UserID, core.ErrUnauthenticated)
	}
	s.remember(key)
	return p, nil
}

func (s *Service) recentlyVerified(
	key [32]byte,
) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.verified[key]
	return ok && s.now().Before(until)
}

func (s *Service) remember(
	key [32]byte,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, until := range s.verified {
		if !now.Before(until) {
			delete(s.verified, k)
		}
	}
	s.verified[key] = now.Add(verifiedTTL)
}

// accessQuery yields, for every repository id, what the principal ($1 user id, $2 the organization a token
// reaches or 0) may do on it: 'write', 'read' or the empty string. An administrator of the repository's
// organization, or of one above it, writes; otherwise a permission or anonymous read decides. A token uses the
// user's rights only within its organization and those below it, and never reads less than anonymous. Being a
// platform administrator opens nothing. It is the single statement of the access rule, read by Authorize and Readable.
const accessQuery = `WITH administered AS (
			SELECT below.id FROM memberships m, organizations_below(m.organization_id) below WHERE m.user_id = $1 AND m.role = 'admin'
		), reach AS (
			SELECT id FROM organizations_below($2)
		)
	SELECT r.id,
		CASE WHEN r.within AND r.organization_id IN (SELECT id FROM administered) THEN 'write'
			WHEN r.within AND p.permission IS NOT NULL THEN p.permission
			WHEN r.anonymous_read THEN 'read'
			ELSE '' END AS access
	FROM (SELECT id, organization_id, anonymous_read, $2::bigint = 0 OR organization_id IN (SELECT id FROM reach) AS within
		FROM repositories) r
	LEFT JOIN repository_permissions p ON p.repository_id = r.id AND p.user_id = $1`

// Authorize implements core.Authorizer.
func (s *Service) Authorize(
	r *http.Request,
	repo meta.Repository,
	write bool,
) error {
	// A signed path reads, or takes an upload to, that path alone, without credentials.
	if (!write && s.signedRead(r)) || (write && s.signedPut(r)) {
		return nil
	}
	p, err := s.authenticate(r)
	if err != nil {
		return err
	}
	return s.authorize(r.Context(), p, repo, write)
}

// authorize checks that p may read repo, or write it when write is set.
func (s *Service) authorize(
	ctx context.Context,
	p Principal,
	repo meta.Repository,
	write bool,
) error {
	if !p.reaches(repo.ID, write) {
		return fmt.Errorf("a scoped token of another repository or mode on %s: %w", repo.Name, core.ErrForbidden)
	}
	var access string
	err := s.pool.QueryRow(ctx, `SELECT access FROM (`+accessQuery+`) a WHERE a.id = $3`, p.UserID, p.OrganizationID, repo.ID).Scan(&access)
	if err != nil {
		return fmt.Errorf("read access of user %d to repository %d: %w", p.UserID, repo.ID, err)
	}
	if access == string(Write) || (access == string(Read) && !write) {
		return nil
	}
	if p.UserID == 0 {
		return core.ErrUnauthenticated
	}
	return fmt.Errorf("user %d may not %s %s: %w", p.UserID, map[bool]string{false: "read", true: "write"}[write], repo.Name, core.ErrForbidden)
}

// Readable returns the ids of the repositories the principal may read.
func (s *Service) Readable(
	ctx context.Context,
	p Principal,
) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id FROM (`+accessQuery+`) a WHERE a.access <> ''`, p.UserID, p.OrganizationID)
	if err != nil {
		return nil, fmt.Errorf("list repositories readable by user %d: %w", p.UserID, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("list repositories readable by user %d: %w", p.UserID, err)
	}
	return slices.DeleteFunc(ids, func(id int64) bool {
		return !p.reaches(id, false)
	}), nil
}
