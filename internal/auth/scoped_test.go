// SPDX-License-Identifier: EUPL-1.2

package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// repository returns the repository of w named name.
func (w *world) repository(
	t *testing.T,
	name string,
) meta.Repository {
	t.Helper()
	repo, err := w.env.DB.RepositoryByName(context.Background(), w.env.Org.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// bearer is a request carrying token.
func bearer(
	token string,
) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

// issue returns a scoped token of repo for the user signing in with password, or the error issuing it.
func issue(
	w *world,
	user string,
	password string,
	repo meta.Repository,
	write bool,
) (string, error) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if user != "" {
		r.SetBasicAuth(user, password)
	}
	token, _, err := w.env.Auth.ScopedToken(r, repo, write)
	return token, err
}

func TestAScopedTokenReachesItsRepositoryAloneWithinItsUsersRights(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	private, public := w.repository(t, "private"), w.repository(t, "public")
	if _, err := issue(w, "dev", "dev-password", private, false); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a token of a repository the user may not read = %v, want ErrForbidden", err)
	}
	if err := w.env.Auth.Grant(ctx, w.userID, private.ID, auth.Read); err != nil {
		t.Fatal(err)
	}
	if _, err := issue(w, "dev", "dev-password", private, true); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a writing token of a repository the user reads only = %v, want ErrForbidden", err)
	}
	token, err := issue(w, "dev", "dev-password", private, false)
	if err != nil || !strings.HasPrefix(token, auth.ScopedPrefix) {
		t.Fatalf("token = %q, %v", token, err)
	}
	if err := w.env.Auth.Authorize(bearer(token), private, false); err != nil {
		t.Errorf("the token reading its repository = %v", err)
	}
	if err := w.env.Auth.Authorize(bearer(token), private, true); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("a reading token writing = %v, want ErrForbidden", err)
	}
	if err := w.env.Auth.Authorize(bearer(token), public, false); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("the token reading another repository, even a public one = %v, want ErrForbidden", err)
	}
	// Outside its repository, as on the API or the pages, the token is no one's.
	if _, err := w.env.Auth.Authenticate(bearer(token)); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("the token authenticating outside its repository = %v, want ErrUnauthenticated", err)
	}
	if _, _, err := w.env.Auth.ScopedToken(bearer(token), private, false); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("a scoped token asking for another token = %v, want ErrUnauthenticated", err)
	}
	if ids, err := w.env.Auth.ReadableBy(bearer(token)); err != nil || len(ids) != 2 {
		t.Errorf("repositories its user reads = %v, %v; want both", ids, err)
	}
	// The token carries no right of its own: one revoked since is gone for it too.
	if err := w.env.Auth.Revoke(ctx, w.userID, private.ID); err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.Authorize(bearer(token), private, false); !errors.Is(err, core.ErrForbidden) {
		t.Errorf("the token after its user lost the right = %v, want ErrForbidden", err)
	}
	// The first character of the claims changes: each of its six bits is data, unlike the last one's.
	i := len(auth.ScopedPrefix)
	flipped := "A"
	if token[i] == 'A' {
		flipped = "B"
	}
	forged := token[:i] + flipped + token[i+1:]
	if err := w.env.Auth.Authorize(bearer(forged), public, false); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("a forged token = %v, want ErrUnauthenticated", err)
	}
}

func TestAScopedTokenOfADisabledAccountOrAnAnonymousCallerFollowsThem(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	public := w.repository(t, "public")
	anonymous, err := issue(w, "", "", public, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.Authorize(bearer(anonymous), public, false); err != nil {
		t.Errorf("an anonymous token of a public repository = %v", err)
	}
	if _, err := issue(w, "", "", public, true); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("an anonymous writing token = %v, want ErrUnauthenticated", err)
	}
	token, err := issue(w, "dev", "dev-password", public, false)
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if err := w.env.Auth.UpdateUser(ctx, w.userID, false, nil, &disabled); err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.Authorize(bearer(token), public, false); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("the token of a disabled account = %v, want ErrUnauthenticated", err)
	}
}
