// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
)

func post(
	t *testing.T,
	env *coretest.Env,
	path string,
	values url.Values,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPost, path, strings.NewReader(values.Encode()), http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
}

func TestOnlyAdministratorsReachTheAdministration(t *testing.T) {
	env := newEnv(t)
	if page := env.Do(t, http.MethodGet, "/", nil, nil).Body; !strings.Contains(page, `href="/admin/"`) {
		t.Error("an administrator is not offered the administration link")
	}
	env.User, env.Password = "dev", "dev-password"
	if page := env.Do(t, http.MethodGet, "/", nil, nil).Body; strings.Contains(page, `href="/admin/"`) {
		t.Error("a user is offered the administration link")
	}
	for _, r := range []coretest.Response{
		env.Do(t, http.MethodGet, "/admin/", nil, nil),
		post(t, env, "/admin/users", url.Values{"username": {"evil"}, "password": {"evil-password-long"}, "admin": {"on"}}),
	} {
		if r.Status != http.StatusForbidden {
			t.Errorf("a user reaching the administration = %d, want 403", r.Status)
		}
	}
	env.User = ""
	if r := env.Do(t, http.MethodGet, "/admin/", nil, nil); r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), "/login") {
		t.Errorf("anonymous = %d %s, want the login page", r.Status, r.Header.Get("Location"))
	}
}

func TestCreatingARepositoryFromThePage(t *testing.T) {
	env := newEnv(t)
	page := env.Do(t, http.MethodGet, "/admin/", nil, nil).Body
	if !strings.Contains(page, "<option>raw</option>") || !strings.Contains(page, "<option>default</option>") {
		t.Errorf("the form does not offer the formats and blob stores: %s", page)
	}
	ok := post(t, env, "/admin/repositories", url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age_hours": {"2"}, "cleanup_unused_days": {"30"}})
	if ok.Status != http.StatusSeeOther || ok.Header.Get("Location") != "/admin/?done=repository" {
		t.Fatalf("create = %d %s", ok.Status, ok.Body)
	}
	repo, err := env.DB.RepositoryByName(t.Context(), "mirror")
	if err != nil || repo.MetadataMaxAge.Hours() != 2 || repo.CleanupUnusedDays != 30 {
		t.Errorf("created = %+v, %v", repo, err)
	}
	group := post(t, env, "/admin/repositories", url.Values{"name": {"both"}, "format": {"raw"}, "type": {"group"}, "blob_store": {"default"}, "members": {"public, mirror"}})
	if group.Status != http.StatusSeeOther {
		t.Errorf("group = %d %s", group.Status, group.Body)
	}

	refused := post(t, env, "/admin/repositories", url.Values{"name": {"Bad Name"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}})
	if refused.Status != http.StatusBadRequest || !strings.Contains(refused.Body, "must match") {
		t.Errorf("invalid name = %d, want the page again with the reason", refused.Status)
	}
	if r := post(t, env, "/admin/repositories", url.Values{"name": {"x"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}, "cleanup_unused_days": {"soon"}}); r.Status != http.StatusBadRequest {
		t.Errorf("non-numeric cleanup = %d, want 400", r.Status)
	}
	if r := post(t, env, "/admin/repositories", url.Values{"name": {"x"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age_hours": {"4611686018427387904"}}); r.Status != http.StatusBadRequest {
		t.Errorf("max age overflowing a duration = %d, want 400", r.Status)
	}
	if r := post(t, env, "/admin/repositories", url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}}); r.Status != http.StatusConflict {
		t.Errorf("duplicate = %d, want 409", r.Status)
	}
}

func TestTheQuickStartIsOfferedForServedFormatsOnly(t *testing.T) {
	env := newEnv(t)
	// The test server serves raw only, which has no public registry to proxy.
	if page := env.Do(t, http.MethodGet, "/admin/", nil, nil).Body; strings.Contains(page, `id="quick-start"`) {
		t.Error("a quick start is offered without a format to set up")
	}
	if r := post(t, env, "/admin/starter", url.Values{"format": {"maven2"}, "blob_store": {"default"}}); r.Status != http.StatusBadRequest {
		t.Errorf("starter for an unserved format = %d, want 400", r.Status)
	}
}

func TestOnlyKnownConfirmationsAreShown(t *testing.T) {
	env := newEnv(t)
	if page := env.Do(t, http.MethodGet, "/admin/?done=user", nil, nil).Body; !strings.Contains(page, "User created.") {
		t.Error("the user confirmation is missing")
	}
	if page := env.Do(t, http.MethodGet, "/admin/?done=Call+0800", nil, nil).Body; strings.Contains(page, "0800") || strings.Contains(page, `class="toast`) {
		t.Error("the page shows a confirmation the link wrote")
	}
}

func TestManagingUsersAndPermissionsFromThePage(t *testing.T) {
	env := newEnv(t)
	if r := post(t, env, "/admin/users", url.Values{"username": {"ops"}, "password": {"ops-password-long"}}); r.Status != http.StatusSeeOther {
		t.Fatalf("create user = %d %s", r.Status, r.Body)
	}
	if r := post(t, env, "/admin/users", url.Values{"username": {"ops"}, "password": {"ops-password-long"}}); r.Status != http.StatusConflict {
		t.Errorf("duplicate user = %d, want 409", r.Status)
	}
	if page := env.Do(t, http.MethodGet, "/admin/", nil, nil).Body; !strings.Contains(page, "<td>ops</td>") {
		t.Error("the new user is not listed")
	}

	devReads := func() int {
		env.User, env.Password = "dev", "dev-password"
		defer func() {
			env.User, env.Password = "admin", coretest.AdminPassword
		}()
		return env.Do(t, http.MethodGet, "/repository/private/readme.txt", nil, nil).Status
	}
	if r := post(t, env, "/admin/permissions", url.Values{"repository": {"private"}, "username": {"dev"}, "permission": {"read"}}); r.Status != http.StatusSeeOther {
		t.Fatalf("grant = %d %s", r.Status, r.Body)
	}
	if got := devReads(); got != http.StatusOK {
		t.Errorf("after grant = %d, want 200", got)
	}
	post(t, env, "/admin/permissions", url.Values{"repository": {"private"}, "username": {"dev"}, "permission": {"none"}})
	if got := devReads(); got != http.StatusForbidden {
		t.Errorf("after revoke = %d, want 403", got)
	}
}
