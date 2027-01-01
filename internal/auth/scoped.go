// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// ScopedPrefix starts a scoped token, which reaches one repository for ScopedTTL.
const ScopedPrefix = "alvs_"

// ScopedTTL is how long a scoped token lasts; a client asks for another before it ends.
const ScopedTTL = time.Hour

// scopedToken is what the MAC of a scoped token is computed over, apart from the other uses of the index keys.
const scopedToken = "scoped token"

// scopedClaims are what a scoped token says, in big-endian binary: the user, the organization a token of theirs
// was limited to, the repository, whether it writes, and when it expires, in Unix seconds.
type scopedClaims struct {
	User         int64
	Organization int64
	Repository   int64
	Write        bool
	Expires      int64
}

// ScopedToken returns, for the caller of r, a token that reaches repo alone, for writes when write is set, and
// when it expires: what a client hands a storage service of this instance, as the Xet protocol has it. The
// caller must have that access now; the token never opens more than the caller's rights when it is used. A
// scoped token asking for another is refused, so none outlives its hour. It implements core.ScopedIssuer.
func (s *Service) ScopedToken(
	r *http.Request,
	repo meta.Repository,
	write bool,
) (string, time.Time, error) {
	p, err := s.Authenticate(r)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := s.authorize(r.Context(), p, repo, write); err != nil {
		return "", time.Time{}, err
	}
	token, expires := s.issueScoped(p, repo.ID, write)
	return token, expires, nil
}

// issueScoped makes the scoped token of p for the repository id.
func (s *Service) issueScoped(
	p Principal,
	id int64,
	write bool,
) (string, time.Time) {
	expires := s.now().Add(ScopedTTL).Truncate(time.Second)
	claims := scopedClaims{User: p.UserID, Organization: p.OrganizationID, Repository: id, Write: write, Expires: expires.Unix()}
	// A fixed-size struct of integers and a bool always encodes.
	payload, _ := binary.Append(nil, binary.BigEndian, claims)
	_, mac := s.keys.Index(scopedToken, string(payload))
	return ScopedPrefix + base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(mac), expires
}

// byScopedToken authenticates a scoped token: its MAC under any index key, so a rotation in progress breaks none
// handed out, an expiry still ahead, and an account still enabled.
func (s *Service) byScopedToken(
	ctx context.Context,
	token string,
) (Principal, error) {
	encoded, signature, ok := strings.Cut(strings.TrimPrefix(token, ScopedPrefix), ".")
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	var claims scopedClaims
	if !ok || err != nil || len(payload) != binary.Size(claims) {
		return Principal{}, fmt.Errorf("malformed scoped token: %w", core.ErrUnauthenticated)
	}
	// A payload of the struct's size always decodes.
	_, _ = binary.Decode(payload, binary.BigEndian, &claims)
	mac, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !s.signed(scopedToken, string(payload), mac) {
		return Principal{}, fmt.Errorf("scoped token of a wrong signature: %w", core.ErrUnauthenticated)
	}
	if !s.now().Before(time.Unix(claims.Expires, 0)) {
		return Principal{}, fmt.Errorf("expired scoped token: %w", core.ErrUnauthenticated)
	}
	p := Principal{UserID: claims.User, OrganizationID: claims.Organization, Via: ByScopedToken, Scope: claims.Repository, ScopeWrite: claims.Write}
	if p.UserID == 0 {
		return p, nil
	}
	var enabled bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND disabled_at IS NULL)`, p.UserID).Scan(&enabled); err != nil {
		return Principal{}, fmt.Errorf("read user %d: %w", p.UserID, err)
	}
	if !enabled {
		return Principal{}, fmt.Errorf("scoped token of an account gone or disabled: %w", core.ErrUnauthenticated)
	}
	return p, nil
}

// CallerName is the name of the user r authenticates, or core.ErrUnauthenticated for an anonymous one. It
// implements core.Identifier.
func (s *Service) CallerName(
	r *http.Request,
) (string, error) {
	p, err := s.Authenticate(r)
	if err != nil {
		return "", err
	}
	if p.Username == "" {
		return "", core.ErrUnauthenticated
	}
	return p.Username, nil
}

// ReadableBy lists the repositories the user behind r may read, a scoped token counting as its user's: what a
// storage service tells them exists is what they may read anyway. It implements core.ReadableLister.
func (s *Service) ReadableBy(
	r *http.Request,
) ([]int64, error) {
	p, err := s.authenticate(r)
	if err != nil {
		return nil, err
	}
	if p.Via == ByScopedToken {
		p.Via, p.Scope, p.ScopeWrite = ByToken, 0, false
	}
	return s.Readable(r.Context(), p)
}

// signed reports whether mac is the MAC of value for what under one of the index keys.
func (s *Service) signed(
	what string,
	value string,
	mac []byte,
) bool {
	for _, want := range s.keys.Indexes(what, value) {
		if hmac.Equal(mac, want) {
			return true
		}
	}
	return false
}

// reaches reports whether p may use repository id, for writes when write is set: anything but what a scoped
// token leaves out.
func (p Principal) reaches(
	id int64,
	write bool,
) bool {
	if p.Via != ByScopedToken {
		return true
	}
	return p.Scope == id && (p.ScopeWrite || !write)
}
