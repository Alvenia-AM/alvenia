// SPDX-License-Identifier: EUPL-1.2

package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal"
)

type world struct {
	env    *coretest.Env
	userID int64
}

// newWorld has a private and a public hosted repository of the default organization, each holding "file", and a
// user "dev" with password "dev-password", a member of it with no permission yet.
func newWorld(
	t *testing.T,
) *world {
	env := coretest.New(t, raw.Format{})
	for _, r := range []meta.Repository{
		{Name: "private", Format: "raw", Type: meta.Hosted},
		{Name: "public", Format: "raw", Type: meta.Hosted, AnonymousRead: true},
	} {
		env.Repository(t, r)
		if resp := env.Do(t, http.MethodPut, "/repository/default/"+r.Name+"/file", strings.NewReader("content"), nil); resp.Status != http.StatusCreated {
			t.Fatalf("admin PUT = %d", resp.Status)
		}
	}
	id, err := env.Auth.CreateUser(context.Background(), "dev", "dev-password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.DB.SetMembership(context.Background(), id, env.Org.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	return &world{env: env, userID: id}
}

func (w *world) as(
	user string,
	password string,
) {
	w.env.User = user
	w.env.Password = password
}

func (w *world) status(
	t *testing.T,
	method string,
	repo string,
) int {
	t.Helper()
	var body *strings.Reader
	if method == http.MethodPut {
		body = strings.NewReader("new")
	} else {
		body = strings.NewReader("")
	}
	return w.env.Do(t, method, "/repository/default/"+repo+"/file", body, nil).Status
}

func (w *world) grant(
	t *testing.T,
	repo string,
	p auth.Permission,
) {
	t.Helper()
	r, err := w.env.DB.RepositoryByName(context.Background(), w.env.Org.ID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.Grant(context.Background(), w.userID, r.ID, p); err != nil {
		t.Fatal(err)
	}
}

func TestAnonymousReadsOnlyOpenRepositoriesAndNeverWrites(t *testing.T) {
	w := newWorld(t)
	w.as("", "")
	cases := []struct {
		method string
		repo   string
		want   int
	}{
		{http.MethodGet, "public", http.StatusOK},
		{http.MethodGet, "private", http.StatusUnauthorized},
		{http.MethodPut, "public", http.StatusUnauthorized},
	}
	for _, c := range cases {
		if got := w.status(t, c.method, c.repo); got != c.want {
			t.Errorf("anonymous %s %s = %d, want %d", c.method, c.repo, got, c.want)
		}
	}
}

func TestAUserNeedsAPermissionOnTheRepository(t *testing.T) {
	w := newWorld(t)
	w.as("dev", "dev-password")
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusForbidden {
		t.Errorf("GET without permission = %d, want 403", got)
	}

	w.grant(t, "private", auth.Read)
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusOK {
		t.Errorf("GET with read = %d, want 200", got)
	}
	if got := w.status(t, http.MethodPut, "private"); got != http.StatusForbidden {
		t.Errorf("PUT with read = %d, want 403", got)
	}

	w.grant(t, "private", auth.Write)
	if got := w.status(t, http.MethodPut, "private"); got != http.StatusCreated {
		t.Errorf("PUT with write = %d, want 201", got)
	}
	if got := w.status(t, http.MethodDelete, "private"); got != http.StatusNoContent {
		t.Errorf("DELETE with write = %d, want 204", got)
	}
}

func TestWrongCredentialsAreRejectedEvenOnAnOpenRepository(t *testing.T) {
	w := newWorld(t)
	for _, creds := range [][2]string{{"dev", "wrong"}, {"nobody", "dev-password"}, {"dev", auth.TokenPrefix + "forged"}} {
		w.as(creds[0], creds[1])
		if got := w.status(t, http.MethodGet, "public"); got != http.StatusUnauthorized {
			t.Errorf("%s / %s on a public repository = %d, want 401", creds[0], creds[1], got)
		}
	}
}

func TestATokenAuthenticatesAsItsUser(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.grant(t, "private", auth.Read)
	token, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "ci", nil)
	if err != nil {
		t.Fatal(err)
	}

	w.as("dev", token)
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusOK {
		t.Errorf("token as a Basic password = %d, want 200", got)
	}
	w.as("admin", token)
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusUnauthorized {
		t.Errorf("dev's token under the admin name = %d, want 401", got)
	}

	w.as("", "")
	resp := w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, http.Header{"Authorization": {"Bearer " + token}})
	if resp.Status != http.StatusOK {
		t.Errorf("Bearer token = %d, want 200", resp.Status)
	}
	// As Cargo sends it: the token alone, without a scheme.
	resp = w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, http.Header{"Authorization": {token}})
	if resp.Status != http.StatusOK {
		t.Errorf("token alone = %d, want 200", resp.Status)
	}
	resp = w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, http.Header{"X-Nuget-Apikey": {token}})
	if resp.Status != http.StatusOK {
		t.Errorf("token as a NuGet API key = %d, want 200", resp.Status)
	}
	resp = w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, http.Header{"X-Nuget-Apikey": {"not-a-token"}})
	if resp.Status != http.StatusUnauthorized {
		t.Errorf("an API key that is no token = %d, want 401: nothing authenticates", resp.Status)
	}
	resp = w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, http.Header{"Authorization": {"not-a-token"}})
	if resp.Status != http.StatusUnauthorized {
		t.Errorf("an unknown header = %d, want 401: nothing authenticates", resp.Status)
	}

	past := time.Now().Add(-time.Minute)
	expired, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "old", &past)
	if err != nil {
		t.Fatal(err)
	}
	w.as("dev", expired)
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusUnauthorized {
		t.Errorf("expired token = %d, want 401", got)
	}
}

func TestATokenOfAUserWhoseNameDoesNotOpenAuthenticatesNobody(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	token, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.env.Pool.Exec(ctx, `UPDATE users SET username_sealed = set_byte(username_sealed, length(username_sealed) - 1,
		get_byte(username_sealed, length(username_sealed) - 1) # 255) WHERE id = $1`, w.userID); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if p, err := w.env.Auth.Authenticate(r); !errors.Is(err, seal.ErrOpen) || p != (auth.Principal{}) {
		t.Errorf("a token of a user whose name is tampered = %+v, %v; want nobody and ErrOpen", p, err)
	}
}

func TestAPermissionOnAGroupCoversItsMembers(t *testing.T) {
	w := newWorld(t)
	private, err := w.env.DB.RepositoryByName(context.Background(), w.env.Org.ID, "private")
	if err != nil {
		t.Fatal(err)
	}
	w.env.Group(t, "all", "raw", private)
	w.grant(t, "all", auth.Read)
	w.as("dev", "dev-password")
	if got := w.status(t, http.MethodGet, "all"); got != http.StatusOK {
		t.Errorf("GET through the group = %d, want 200", got)
	}
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusForbidden {
		t.Errorf("GET on the member itself = %d, want 403", got)
	}
}

func TestCreateUserRequiresCredentials(t *testing.T) {
	w := newWorld(t)
	for _, c := range [][2]string{{"", "x"}, {"x", ""}} {
		if _, err := w.env.Auth.CreateUser(context.Background(), c[0], c[1], false); err == nil {
			t.Errorf("CreateUser(%q, %q) accepted", c[0], c[1])
		}
	}
	if _, err := w.env.Auth.CreateUser(context.Background(), "dev", "again", false); err == nil {
		t.Error("a second user named dev was accepted")
	}
}

func TestANameIndexedUnderAnOlderIndexKeyStaysTaken(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	kek, first := map[int32][]byte{1: seal.NewKey()}, seal.NewKey()
	before, err := seal.New(kek, map[int32][]byte{1: first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meta.Migrate(ctx, pool, before); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.New(pool, before).CreateUser(ctx, "dev", "dev-long-password", false); err != nil {
		t.Fatal(err)
	}
	// The keys folder gains a second index key: dev is still indexed under the first, and new names under the second.
	during, err := seal.New(kek, map[int32][]byte{1: first, 2: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	s := auth.New(pool, during)
	if _, err := s.CreateUser(ctx, "dev", "again-long-password", false); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("a second dev, under the new index key = %v, want ErrConflict", err)
	}
	if _, err := s.CreateUser(ctx, "ops", "ops-long-password", false); err != nil {
		t.Errorf("a new name under the new index key = %v", err)
	}
	if p, err := s.UserByName(ctx, "dev"); err != nil || p.UserID == 0 {
		t.Errorf("dev, found under the old index key = %+v, %v", p, err)
	}
}

func TestUsersAreListedFoundAndRevoked(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	users, err := w.env.Auth.Users(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Username != "admin" || !users[0].PlatformAdmin || users[1].Username != "dev" || users[1].PlatformAdmin {
		t.Errorf("Users = %+v", users)
	}
	dev, err := w.env.Auth.UserByName(ctx, "dev")
	if err != nil || dev.UserID != w.userID {
		t.Errorf("UserByName = %+v, %v", dev, err)
	}
	if _, err := w.env.Auth.UserByName(ctx, "nobody"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown user = %v, want ErrNotFound", err)
	}

	w.grant(t, "private", auth.Read)
	private, err := w.env.DB.RepositoryByName(ctx, w.env.Org.ID, "private")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.Revoke(ctx, w.userID, private.ID); err != nil {
		t.Fatal(err)
	}
	w.as("dev", "dev-password")
	if got := w.status(t, http.MethodGet, "private"); got != http.StatusForbidden {
		t.Errorf("GET after revoke = %d, want 403", got)
	}
}

func TestLoggingInNeverReducesWhatOneCanRead(t *testing.T) {
	w := newWorld(t)
	w.as("dev", "dev-password")
	if got := w.status(t, http.MethodGet, "public"); got != http.StatusOK {
		t.Errorf("authenticated GET on an anonymous-readable repository = %d, want 200", got)
	}
	if got := w.status(t, http.MethodPut, "public"); got != http.StatusForbidden {
		t.Errorf("authenticated PUT without permission = %d, want 403", got)
	}
}

func TestReadableListsWhatEachCallerMayRead(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	names := func(p auth.Principal) string {
		t.Helper()
		ids, err := w.env.Auth.Readable(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		repos, err := w.env.DB.Repositories(ctx, w.env.Org.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range repos {
			if slices.Contains(ids, r.ID) {
				out = append(out, r.Name)
			}
		}
		return strings.Join(out, ",")
	}
	dev := auth.Principal{UserID: w.userID, Username: "dev"}
	if got := names(auth.Principal{}); got != "public" {
		t.Errorf("anonymous reads %q, want public", got)
	}
	if got := names(dev); got != "public" {
		t.Errorf("dev without permission reads %q, want public", got)
	}
	w.grant(t, "private", auth.Read)
	if got := names(dev); got != "private,public" {
		t.Errorf("dev with read on private reads %q", got)
	}
	if got := names(auth.Principal{UserID: 999, PlatformAdmin: true}); got != "public" {
		t.Errorf("a platform administrator who belongs nowhere reads %q, want public", got)
	}
}

func TestTheCallerKnowsWhatItAuthenticatedWith(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	token, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := w.env.Auth.Login(ctx, "dev", "dev-password")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[auth.Credential]func(*http.Request){
		auth.ByPassword: func(r *http.Request) { r.SetBasicAuth("dev", "dev-password") },
		auth.ByToken:    func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) },
		auth.BySession:  func(r *http.Request) { r.Header.Set("Cookie", auth.SessionCookie+"="+session) },
	}
	for want, sign := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		sign(r)
		if p, err := w.env.Auth.Authenticate(r); err != nil || p.Via != want || p.Username != "dev" {
			t.Errorf("%s = %+v, %v", want, p, err)
		}
	}
	basicToken := httptest.NewRequest(http.MethodGet, "/", nil)
	basicToken.SetBasicAuth("dev", token)
	if p, err := w.env.Auth.Authenticate(basicToken); err != nil || p.Via != auth.ByToken {
		t.Errorf("token as a Basic password = %+v, %v, want via token", p, err)
	}
	if p, err := w.env.Auth.Authenticate(httptest.NewRequest(http.MethodGet, "/", nil)); err != nil || p != (auth.Principal{}) {
		t.Errorf("no credentials = %+v, %v, want the anonymous zero value", p, err)
	}
}

func TestANewPasswordEndsTheSessionsButKeepsTheTokens(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	session, err := w.env.Auth.Login(ctx, "dev", "dev-password")
	if err != nil {
		t.Fatal(err)
	}
	token, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	password := "another-password"
	if err := w.env.Auth.UpdateUser(ctx, w.userID, false, &password, nil); err != nil {
		t.Fatal(err)
	}
	for name, sign := range map[string]func(*http.Request){
		"old password": func(r *http.Request) { r.SetBasicAuth("dev", "dev-password") },
		"session":      func(r *http.Request) { r.Header.Set("Cookie", auth.SessionCookie+"="+session) },
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		sign(r)
		if _, err := w.env.Auth.Authenticate(r); !errors.Is(err, core.ErrUnauthenticated) {
			t.Errorf("%s after the change = %v, want refused", name, err)
		}
	}
	for name, sign := range map[string]func(*http.Request){
		"new password": func(r *http.Request) { r.SetBasicAuth("dev", password) },
		"token":        func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) },
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		sign(r)
		if p, err := w.env.Auth.Authenticate(r); err != nil || p.Username != "dev" {
			t.Errorf("%s after the change = %+v, %v", name, p, err)
		}
	}
}

func TestTheLastAdministratorStays(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	admin, err := w.env.Auth.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.UpdateUser(ctx, admin.UserID, false, nil, nil); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("demote the only administrator = %v, want ErrConflict", err)
	}
	if err := w.env.Auth.DeleteUser(ctx, admin.UserID); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("delete the only administrator = %v, want ErrConflict", err)
	}
	if err := w.env.Auth.UpdateUser(ctx, w.userID, true, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.UpdateUser(ctx, admin.UserID, false, nil, nil); err != nil {
		t.Errorf("demote one of two administrators = %v", err)
	}
	if err := w.env.Auth.DeleteUser(ctx, w.userID); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("delete the administrator left = %v, want ErrConflict", err)
	}
}

func TestASessionLastsUntilLogout(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.grant(t, "private", auth.Read)
	if _, err := w.env.Auth.Login(ctx, "dev", "wrong"); err == nil {
		t.Error("Login accepted a wrong password")
	}
	session, err := w.env.Auth.Login(ctx, "dev", "dev-password")
	if err != nil {
		t.Fatal(err)
	}
	w.as("", "")
	cookie := http.Header{"Cookie": {auth.SessionCookie + "=" + session}}
	if r := w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, cookie); r.Status != http.StatusOK {
		t.Errorf("GET with the session cookie = %d, want 200", r.Status)
	}
	if err := w.env.Auth.Logout(ctx, session); err != nil {
		t.Fatal(err)
	}
	if r := w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, cookie); r.Status != http.StatusUnauthorized {
		t.Errorf("GET after logout = %d, want 401", r.Status)
	}
}

func TestAUserListsAndRevokesOnlyTheTokensTheyIssued(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.grant(t, "private", auth.Read)
	past := time.Now().Add(-time.Hour)
	for name, expires := range map[string]*time.Time{"laptop": nil, "old": &past} {
		if _, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, name, expires); err != nil {
			t.Fatal(err)
		}
	}
	// A token named like a session is still a token, and a session is never one.
	if _, err := w.env.Auth.CreateToken(ctx, w.userID, w.env.Org.ID, "session-ci", nil); err != nil {
		t.Fatal(err)
	}
	session, err := w.env.Auth.Login(ctx, "dev", "dev-password")
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := w.env.Auth.Tokens(ctx, w.userID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tk := range tokens {
		names = append(names, tk.Name)
	}
	if !slices.Equal(names, []string{"laptop", "session-ci"}) {
		t.Errorf("Tokens = %v, want the unexpired tokens issued, without the session", names)
	}

	if err := w.env.Auth.RevokeToken(ctx, w.userID, "laptop"); err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.RevokeToken(ctx, w.userID, "laptop"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("revoking twice = %v, want ErrNotFound", err)
	}
	other, err := w.env.Auth.CreateUser(ctx, "ops", "ops-password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.RevokeToken(ctx, other, "session-ci"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("another user revoked a token of dev: %v", err)
	}
	w.as("", "")
	cookie := http.Header{"Cookie": {auth.SessionCookie + "=" + session}}
	if r := w.env.Do(t, http.MethodGet, "/repository/default/private/file", nil, cookie); r.Status != http.StatusOK {
		t.Errorf("the session no longer works after revoking tokens: %d", r.Status)
	}
}

func TestASignedAddressReadsAPrivateFileWithoutCredentialsButWritesNothing(t *testing.T) {
	w := newWorld(t)
	path := "/repository/default/private/file"
	query := "?" + w.env.Auth.SignPath(path).Encode()
	w.env.User = ""
	if r := w.env.Do(t, http.MethodGet, path, nil, nil); r.Status != http.StatusUnauthorized {
		t.Fatalf("an anonymous read of a private file = %d, want 401", r.Status)
	}
	if r := w.env.Do(t, http.MethodGet, path+query, nil, nil); r.Status != http.StatusOK || r.Body != "content" {
		t.Errorf("a signed read = %d %q", r.Status, r.Body)
	}
	if r := w.env.Do(t, http.MethodPut, path+query, strings.NewReader("x"), nil); r.Status != http.StatusUnauthorized {
		t.Errorf("a signed write = %d, want 401", r.Status)
	}
}

func TestADisabledAccountCannotSignInNorUseItsSessionUntilEnabled(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	session, err := w.env.Auth.Login(ctx, "dev", "dev-password")
	if err != nil {
		t.Fatal(err)
	}
	signs := map[string]func(*http.Request){
		"password": func(r *http.Request) { r.SetBasicAuth("dev", "dev-password") },
		"session":  func(r *http.Request) { r.Header.Set("Cookie", auth.SessionCookie+"="+session) },
	}
	authenticate := func(sign func(*http.Request)) error {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		sign(r)
		_, err := w.env.Auth.Authenticate(r)
		return err
	}
	disabled, enabled := true, false
	if err := w.env.Auth.UpdateUser(ctx, w.userID, false, nil, &disabled); err != nil {
		t.Fatal(err)
	}
	for name, sign := range signs {
		if err := authenticate(sign); !errors.Is(err, core.ErrUnauthenticated) {
			t.Errorf("%s of a disabled account = %v, want refused", name, err)
		}
	}
	if _, err := w.env.Auth.Login(ctx, "dev", "dev-password"); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("sign-in of a disabled account = %v, want refused", err)
	}
	if u, err := w.env.Auth.UserByName(ctx, "dev"); err != nil || !u.Disabled {
		t.Errorf("disabled account read = %+v, %v", u, err)
	}
	if err := w.env.Auth.UpdateUser(ctx, w.userID, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	if u, _ := w.env.Auth.UserByName(ctx, "dev"); !u.Disabled {
		t.Error("an update that leaves the state out enabled the account")
	}
	if err := w.env.Auth.UpdateUser(ctx, w.userID, false, nil, &enabled); err != nil {
		t.Fatal(err)
	}
	for name, sign := range signs {
		if err := authenticate(sign); err != nil {
			t.Errorf("%s of the account enabled again = %v", name, err)
		}
	}
}

func TestADisabledAdministratorDoesNotCountAsTheOneToKeep(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	admin, err := w.env.Auth.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if err := w.env.Auth.UpdateUser(ctx, admin.UserID, true, nil, &disabled); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("disable the only administrator = %v, want ErrConflict", err)
	}
	if err := w.env.Auth.UpdateUser(ctx, w.userID, true, nil, &disabled); err != nil {
		t.Fatalf("make dev a disabled administrator: %v", err)
	}
	if err := w.env.Auth.UpdateUser(ctx, admin.UserID, false, nil, nil); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("demote the only active administrator = %v, want ErrConflict", err)
	}
	if err := w.env.Auth.DeleteUser(ctx, admin.UserID); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("delete the only active administrator = %v, want ErrConflict", err)
	}
	enabled := false
	if err := w.env.Auth.UpdateUser(ctx, w.userID, true, nil, &enabled); err != nil {
		t.Fatal(err)
	}
	if err := w.env.Auth.UpdateUser(ctx, admin.UserID, true, nil, &disabled); err != nil {
		t.Errorf("disable one of two active administrators = %v", err)
	}
}
