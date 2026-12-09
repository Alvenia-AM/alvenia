// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// newEnv holds a private and a public hosted repository and a group of both,
// each hosted one with org/lib/lib-1.0.jar and readme.txt, and a user "dev" without permission.
func newEnv(
	t *testing.T,
) *coretest.Env {
	env := coretest.New(t, raw.Format{})
	var members []meta.Repository
	for _, r := range []meta.Repository{
		{Name: "private", Format: "raw", Type: meta.Hosted},
		{Name: "public", Format: "raw", Type: meta.Hosted, AnonymousRead: true},
	} {
		members = append(members, env.Repository(t, r))
		for _, path := range []string{"org/lib/lib-1.0.jar", "readme.txt"} {
			env.Do(t, http.MethodPut, "/repository/default/"+r.Name+"/"+path, strings.NewReader(r.Name+" content"), nil)
		}
	}
	env.Group(t, "all", "raw", members...)
	dev, err := env.Auth.CreateUser(context.Background(), "dev", "dev-password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.DB.SetMembership(context.Background(), dev, env.Org.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestTheRepositoryListShowsWhatTheCallerMayRead(t *testing.T) {
	env := newEnv(t)
	page := env.Do(t, http.MethodGet, "/", nil, nil).Body
	for _, name := range []string{"private", "public", "all"} {
		if !strings.Contains(page, `href="/browse/default/`+name+`/"`) {
			t.Errorf("the admin does not see %s", name)
		}
	}
	env.User = ""
	page = env.Do(t, http.MethodGet, "/", nil, nil).Body
	if !strings.Contains(page, `href="/browse/default/public/"`) || strings.Contains(page, "private") {
		t.Errorf("anonymous list is wrong: %s", page)
	}
	if !strings.Contains(page, `href="/login"`) {
		t.Error("anonymous page offers no sign in")
	}
}

func TestBrowsingFolders(t *testing.T) {
	env := newEnv(t)
	root := env.Do(t, http.MethodGet, "/browse/default/private/", nil, nil)
	if root.Status != http.StatusOK || !strings.Contains(root.Body, `href="/browse/default/private/org/"`) || !strings.Contains(root.Body, `href="/repository/default/private/readme.txt"`) {
		t.Errorf("root = %d %s", root.Status, root.Body)
	}
	lib := env.Do(t, http.MethodGet, "/browse/default/private/org/lib/", nil, nil)
	if !strings.Contains(lib.Body, `href="/repository/default/private/org/lib/lib-1.0.jar"`) || !strings.Contains(lib.Body, "15\u00a0B") {
		t.Errorf("org/lib/ = %s", lib.Body)
	}
	if r := env.Do(t, http.MethodGet, "/browse/default/private/org", nil, nil); r.Status != http.StatusFound || r.Header.Get("Location") != "/browse/default/private/org/" {
		t.Errorf("folder without slash = %d %s", r.Status, r.Header.Get("Location"))
	}
	group := env.Do(t, http.MethodGet, "/browse/default/all/", nil, nil).Body
	if strings.Index(group, "/browse/default/private/") > strings.Index(group, "/browse/default/public/") {
		t.Errorf("group members not listed in resolution order: %s", group)
	}
	if r := env.Do(t, http.MethodGet, "/browse/default/nope/", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("unknown repository = %d, want 404", r.Status)
	}
}

func TestBrowsingAPrivateRepository(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	r := env.Do(t, http.MethodGet, "/browse/default/private/org/", nil, nil)
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/login?next="+url.QueryEscape("/browse/default/private/org/") {
		t.Errorf("anonymous = %d %s, want a redirect to the login page", r.Status, r.Header.Get("Location"))
	}
	env.User, env.Password = "dev", "dev-password"
	if r := env.Do(t, http.MethodGet, "/browse/default/private/", nil, nil); r.Status != http.StatusForbidden {
		t.Errorf("dev without permission = %d, want 403", r.Status)
	}
}

func TestSearchFindsOnlyReadableAssets(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	page := env.Do(t, http.MethodGet, "/search?q=LIB-1", nil, nil).Body
	if !strings.Contains(page, `href="/repository/default/public/org/lib/lib-1.0.jar"`) || strings.Contains(page, "/repository/default/private/") {
		t.Errorf("anonymous search = %s", page)
	}
	if page := env.Do(t, http.MethodGet, "/search?q=l", nil, nil).Body; strings.Contains(page, "No match") || strings.Contains(page, "lib-1.0.jar") {
		t.Errorf("a one-letter query ran: %s", page)
	}
	if page := env.Do(t, http.MethodGet, "/search?q=zzz", nil, nil).Body; !strings.Contains(page, "No match") {
		t.Errorf("an unmatched query says nothing: %s", page)
	}
}

func TestSigningInAndOut(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	form := func(values url.Values) coretest.Response {
		return env.Do(t, http.MethodPost, "/login", strings.NewReader(values.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
	}

	failed := form(url.Values{"username": {"dev"}, "password": {"wrong"}, "next": {"/search"}})
	if failed.Status != http.StatusUnauthorized || !strings.Contains(failed.Body, "Wrong username or password") || failed.Header.Get("Set-Cookie") != "" {
		t.Errorf("wrong password = %d, cookie %q", failed.Status, failed.Header.Get("Set-Cookie"))
	}

	ok := form(url.Values{"username": {"dev"}, "password": {"dev-password"}, "next": {"/search"}})
	cookie := ok.Header.Get("Set-Cookie")
	if ok.Status != http.StatusSeeOther || ok.Header.Get("Location") != "/search" {
		t.Errorf("sign in = %d to %s", ok.Status, ok.Header.Get("Location"))
	}
	// Secure even over plain HTTP, as here: the session never travels unencrypted.
	for _, attr := range []string{auth.SessionCookie + "=", "HttpOnly", "Secure", "SameSite=Strict", "Max-Age=43200"} {
		if !strings.Contains(cookie, attr) {
			t.Errorf("session cookie %q lacks %s", cookie, attr)
		}
	}
	session := http.Header{"Cookie": {strings.SplitN(cookie, ";", 2)[0]}}
	if page := env.Do(t, http.MethodGet, "/", nil, session).Body; !strings.Contains(page, "dev") || !strings.Contains(page, "Sign out") {
		t.Error("the signed-in page does not name the user")
	}

	out := env.Do(t, http.MethodPost, "/logout", nil, session)
	if out.Status != http.StatusSeeOther || !strings.Contains(out.Header.Get("Set-Cookie"), "Max-Age=0") {
		t.Errorf("sign out = %d, cookie %q", out.Status, out.Header.Get("Set-Cookie"))
	}
	if page := env.Do(t, http.MethodGet, "/", nil, session).Body; strings.Contains(page, "Sign out") {
		t.Error("the session still works after signing out")
	}

	if r := form(url.Values{"username": {"dev"}, "password": {"dev-password"}, "next": {"//evil.example"}}); r.Header.Get("Location") != "/" {
		t.Errorf("next //evil.example redirected to %q, want /", r.Header.Get("Location"))
	}
}

func TestPagesForbidForeignScriptsAndFraming(t *testing.T) {
	env := newEnv(t)
	csp := env.Do(t, http.MethodGet, "/login", nil, nil).Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "base-uri 'none'") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
}

func TestPagesAndAssetsStayIsolatedFromOtherOrigins(t *testing.T) {
	env := newEnv(t)
	for _, target := range []string{"/login", "/static/alvenia.css"} {
		h := env.Do(t, http.MethodGet, target, nil, nil).Header
		for name, want := range map[string]string{
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Embedder-Policy": "require-corp",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if got := h.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", target, name, got, want)
			}
		}
		if !strings.Contains(h.Get("Permissions-Policy"), "camera=()") {
			t.Errorf("%s: Permissions-Policy = %q", target, h.Get("Permissions-Policy"))
		}
	}
}

func TestTheGuideExplainsTypesAndSetup(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	r := env.Do(t, http.MethodGet, "/guide", nil, nil)
	for _, want := range []string{"hosted", "proxy", "group", "maven-all", "&lt;mirrorOf&gt;*&lt;/mirrorOf&gt;", "twine upload", "docker push"} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	if r.Status != http.StatusOK {
		t.Errorf("guide = %d", r.Status)
	}
}

func TestAFilePageShowsItsDetailsAndHowToFetchIt(t *testing.T) {
	env := newEnv(t)
	page := env.Do(t, http.MethodGet, "/browse/default/private/org/lib/lib-1.0.jar", nil, nil)
	asset, err := env.DB.Asset(t.Context(), mustRepo(t, env, "private").ID, "org/lib/lib-1.0.jar")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{string(asset.Digest), "curl -u me -O " + env.URL + "/repository/default/private/org/lib/lib-1.0.jar", "never"} {
		if !strings.Contains(page.Body, want) {
			t.Errorf("the file page lacks %q", want)
		}
	}
	env.Do(t, http.MethodGet, "/repository/default/private/org/lib/lib-1.0.jar", nil, nil)
	if again := env.Do(t, http.MethodGet, "/browse/default/private/org/lib/lib-1.0.jar", nil, nil).Body; strings.Contains(again, ">never<") || !strings.Contains(again, "just now") {
		t.Error("the file page does not show the download that just happened")
	}
	if r := env.Do(t, http.MethodGet, "/browse/default/private/org/lib", nil, nil); r.Status != http.StatusFound {
		t.Errorf("a folder without slash = %d, want a temporary redirect, since a file may come at that path", r.Status)
	}
}

func mustRepo(
	t *testing.T,
	env *coretest.Env,
	name string,
) meta.Repository {
	t.Helper()
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestTheHomePageSumsWhatTheCallerMayRead(t *testing.T) {
	env := newEnv(t)
	// Each hosted repository holds lib-1.0.jar and readme.txt; the admin reads both, 4 files.
	page := env.Do(t, http.MethodGet, "/", nil, nil).Body
	if !strings.Contains(page, `<div class="h2 mb-0">4</div>`) {
		t.Errorf("the admin does not see 4 files: %s", page)
	}
	env.User = ""
	if page := env.Do(t, http.MethodGet, "/", nil, nil).Body; !strings.Contains(page, `<div class="h2 mb-0">2</div>`) {
		t.Error("anonymous does not see the 2 files of the public repository")
	}
}

func TestSearchCanBeNarrowedToAFormat(t *testing.T) {
	env := newEnv(t)
	if page := env.Do(t, http.MethodGet, "/search?q=readme&format=raw", nil, nil).Body; !strings.Contains(page, "readme.txt") {
		t.Error("the raw format finds nothing")
	}
	if page := env.Do(t, http.MethodGet, "/search?q=readme&format=npm", nil, nil).Body; !strings.Contains(page, "No match") {
		t.Error("a format no repository has still finds raw files")
	}
}

func TestAUserManagesTheirTokensFromThePage(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	if r := env.Do(t, http.MethodGet, "/tokens", nil, nil); r.Status != http.StatusSeeOther {
		t.Errorf("anonymous = %d, want the login page", r.Status)
	}
	env.User, env.Password = "dev", "dev-password"
	if page := env.Do(t, http.MethodGet, "/tokens", nil, nil).Body; !strings.Contains(page, `<option value="default">Default</option>`) {
		t.Error("the form does not offer the organization dev belongs to")
	}
	if r := post(t, env, "/tokens", url.Values{"name": {"laptop"}, "organization": {"acme"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a token for an organization dev is not in = %d, want 400", r.Status)
	}
	created := post(t, env, "/tokens", url.Values{"name": {"laptop"}, "organization": {"default"}, "expires_days": {"30"}})
	if created.Status != http.StatusCreated || !strings.Contains(created.Body, auth.TokenPrefix) || created.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("create = %d, cache %q", created.Status, created.Header.Get("Cache-Control"))
	}
	listed := env.Do(t, http.MethodGet, "/tokens", nil, nil).Body
	if !strings.Contains(listed, "laptop") || strings.Contains(listed, auth.TokenPrefix) || !strings.Contains(listed, `<td class="text-secondary">default</td>`) {
		t.Error("the list misses the token or its organization, or shows its value again")
	}
	if r := post(t, env, "/tokens", url.Values{"name": {"laptop"}, "organization": {"default"}}); r.Status != http.StatusConflict {
		t.Errorf("duplicate = %d, want 409", r.Status)
	}
	if r := post(t, env, "/tokens", url.Values{"name": {"x"}, "organization": {"default"}, "expires_days": {"soon"}}); r.Status != http.StatusBadRequest {
		t.Errorf("non-numeric lifetime = %d, want 400", r.Status)
	}
	revoked := post(t, env, "/tokens/laptop/revoke", nil)
	if revoked.Status != http.StatusSeeOther {
		t.Fatalf("revoke = %d", revoked.Status)
	}
	if page := env.Do(t, http.MethodGet, "/tokens?done=revoked", nil, nil).Body; strings.Contains(page, ">laptop<") || !strings.Contains(page, "Token revoked.") {
		t.Error("the token is still listed after revoking it")
	}
}

func TestFormsPostedFromAnotherSiteAreRefused(t *testing.T) {
	env := newEnv(t)
	env.User, env.Password = "dev", "dev-password"
	crossSite := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"cross-site"}}
	for _, path := range []string{"/tokens", "/platform/users", "/admin/default/members", "/logout"} {
		if r := env.Do(t, http.MethodPost, path, strings.NewReader("name=x"), crossSite); r.Status != http.StatusForbidden {
			t.Errorf("cross-site POST %s = %d, want 403", path, r.Status)
		}
	}
	sameSite := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"same-origin"}}
	if r := env.Do(t, http.MethodPost, "/tokens", strings.NewReader("name=mine&organization=default"), sameSite); r.Status != http.StatusCreated {
		t.Errorf("same-origin POST /tokens = %d, want 201", r.Status)
	}
}

func TestAFileNameWithURLCharactersKeepsWorkingLinks(t *testing.T) {
	env := newEnv(t)
	env.Do(t, http.MethodPut, "/repository/default/public/docs/a%23b.txt", strings.NewReader("x"), nil)
	folder := env.Do(t, http.MethodGet, "/browse/default/public/docs/", nil, nil).Body
	if !strings.Contains(folder, `href="/browse/default/public/docs/a%23b.txt"`) || !strings.Contains(folder, `href="/repository/default/public/docs/a%23b.txt"`) {
		t.Fatalf("the links do not escape #: %s", folder)
	}
	page := env.Do(t, http.MethodGet, "/browse/default/public/docs/a%23b.txt", nil, nil)
	if page.Status != http.StatusOK || !strings.Contains(page.Body, env.URL+"/repository/default/public/docs/a%23b.txt") {
		t.Errorf("file page = %d, download URL missing", page.Status)
	}
}

func TestATokenLifetimeOutsideItsBoundsIsRefused(t *testing.T) {
	env := newEnv(t)
	env.User, env.Password = "dev", "dev-password"
	for _, days := range []string{"0", "-3", "99999999999"} {
		if r := post(t, env, "/tokens", url.Values{"name": {"t" + days}, "organization": {"default"}, "expires_days": {days}}); r.Status != http.StatusBadRequest {
			t.Errorf("lifetime %s = %d, want 400", days, r.Status)
		}
	}
}

func TestARepositoryPageShowsItsOwnSetup(t *testing.T) {
	env := newEnv(t)
	host := strings.TrimPrefix(env.URL, "http://")
	hosted := env.Do(t, http.MethodGet, "/browse/default/private/", nil, nil).Body
	if !strings.Contains(hosted, "curl -u me --upload-file file.tar.gz "+env.URL+"/repository/default/private/") {
		t.Errorf("the hosted page does not show how to publish to %s: %s", host, hosted)
	}
	group := env.Do(t, http.MethodGet, "/browse/default/all/", nil, nil).Body
	if !strings.Contains(group, env.URL+"/repository/default/all/") || strings.Contains(group, "--upload-file") {
		t.Errorf("the group page offers to publish, or misses its URL: %s", group)
	}
}
