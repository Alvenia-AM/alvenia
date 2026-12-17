// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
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

// get reads a page and fails the test unless it answers 200 with the whole page: a template failing
// half-way has already sent its status.
func get(
	t *testing.T,
	env *coretest.Env,
	path string,
) string {
	t.Helper()
	return getWith(t, env, path, nil)
}

// getWith reads a page as get does, with header, such as the cookie a form left.
func getWith(
	t *testing.T,
	env *coretest.Env,
	path string,
	header http.Header,
) string {
	t.Helper()
	r := env.Do(t, http.MethodGet, path, nil, header)
	if r.Status != http.StatusOK || !strings.HasSuffix(strings.TrimSpace(r.Body), "</html>") {
		t.Fatalf("GET %s = %d, cut short or failed: %s", path, r.Status, r.Body)
	}
	return r.Body
}

// redirected checks that a form succeeded and led to next, leaving the confirmation done, none if empty; it returns
// the cookie a browser would send to next.
func redirected(
	t *testing.T,
	r coretest.Response,
	next string,
	done string,
) http.Header {
	t.Helper()
	if r.Status != http.StatusSeeOther || r.Header.Get("Location") != next {
		t.Fatalf("form = %d to %q %s, want 303 to %q", r.Status, r.Header.Get("Location"), r.Body, next)
	}
	cookie := r.Header.Get("Set-Cookie")
	if done == "" {
		if cookie != "" {
			t.Fatalf("the redirect to %s sets %q", next, cookie)
		}
		return nil
	}
	if !strings.HasPrefix(cookie, "alvenia_done="+done+";") {
		t.Fatalf("the redirect to %s sets %q, want the confirmation %s", next, cookie, done)
	}
	return http.Header{"Cookie": {strings.SplitN(cookie, ";", 2)[0]}}
}

func TestOnlyAdministratorsReachTheAdministration(t *testing.T) {
	env := newEnv(t)
	if page := get(t, env, "/"); !strings.Contains(page, `href="/admin/"`) {
		t.Error("an administrator is not offered the administration link")
	}
	redirected(t, env.Do(t, http.MethodGet, "/admin/", nil, nil), "/admin/default/repositories", "")
	redirected(t, env.Do(t, http.MethodGet, "/admin/default/", nil, nil), "/admin/default/repositories", "")
	redirected(t, env.Do(t, http.MethodGet, "/platform/", nil, nil), "/platform/organizations", "")

	pages := []string{"/admin/default/repositories", "/admin/default/create/repository", "/admin/default/repositories/private", "/admin/default/members", "/platform/organizations", "/admin/default/blob-stores", "/admin/default/create/blob-store", "/admin/default/blob-stores/default", "/platform/users", "/platform/create/user", "/platform/users/dev"}
	forms := []string{"/admin/default/repositories", "/admin/default/starter", "/admin/default/repositories/private", "/admin/default/repositories/all/members", "/admin/default/repositories/private/permissions", "/admin/default/repositories/private/delete", "/admin/default/members", "/admin/default/members/dev/delete", "/platform/organizations", "/platform/organizations/default/administrators", "/platform/organizations/default/delete", "/admin/default/blob-stores", "/admin/default/blob-stores/default", "/admin/default/blob-stores/default/delete", "/platform/users", "/platform/users/dev", "/platform/users/dev/delete"}
	for _, p := range pages {
		get(t, env, p)
	}

	// A member who administers nothing: the organization's pages do not exist for them, the platform's are closed.
	env.User, env.Password = "dev", "dev-password"
	if page := get(t, env, "/"); strings.Contains(page, `href="/admin/"`) || strings.Contains(page, `href="/platform/"`) {
		t.Error("a user is offered the administration link")
	}
	refusal := func(p string) int {
		if strings.HasPrefix(p, "/platform/") {
			return http.StatusForbidden
		}
		return http.StatusNotFound
	}
	for _, p := range pages {
		if r := env.Do(t, http.MethodGet, p, nil, nil); r.Status != refusal(p) {
			t.Errorf("a user reading %s = %d, want %d", p, r.Status, refusal(p))
		}
	}
	for _, p := range forms {
		if r := post(t, env, p, url.Values{"username": {"dev"}, "admin": {"on"}, "role": {"admin"}}); r.Status != refusal(p) {
			t.Errorf("a user posting to %s = %d, want %d", p, r.Status, refusal(p))
		}
	}
	dev, _ := env.Auth.UserByName(context.Background(), "dev")
	if dev.PlatformAdmin {
		t.Error("a user made themselves an administrator")
	}
	if seen, _ := env.Auth.Organizations(context.Background(), dev); len(seen) != 1 || seen[0].Role != meta.OrgMember {
		t.Errorf("dev is now %+v in the default organization, want a member still", seen)
	}

	env.User = ""
	if r := env.Do(t, http.MethodGet, "/platform/users", nil, nil); r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), "/login") {
		t.Errorf("anonymous = %d %s, want the login page", r.Status, r.Header.Get("Location"))
	}
}

func TestTheMenuMarksTheSectionOfThePage(t *testing.T) {
	env := newEnv(t)
	for path, entry := range map[string]string{
		"/admin/default/repositories/private": "/admin/default/repositories",
		"/admin/default/create/blob-store":    "/admin/default/blob-stores",
		"/platform/users/dev":                 "/platform/users",
	} {
		if page := get(t, env, path); !strings.Contains(page, `href="`+entry+`" aria-current="page"`) || strings.Count(page, `aria-current="page"`) != 2 {
			t.Errorf("%s does not mark %s alone in the administration menu", path, entry)
		}
	}
}

func TestTheRepositoryListFiltersAndTellsWhatEachHolds(t *testing.T) {
	env := newEnv(t)
	page := get(t, env, "/admin/default/repositories")
	// private and public each hold two files; the group all holds none of its own.
	if !strings.Contains(page, "Showing 1 to 3 of 3 repositories.") || !strings.Contains(page, `<td class="text-end">2</td>`) {
		t.Errorf("the list misses repositories or what they hold: %s", page)
	}
	for query, want := range map[string]string{
		"q=pri":                  "Showing 1 to 1 of 1 repository.",
		"q=PRI":                  "Showing 1 to 1 of 1 repository.",
		"type=group":             "Showing 1 to 1 of 1 repository.",
		"format=raw&type=hosted": "Showing 1 to 2 of 2 repositories.",
		"q=nothing":              "No repository matches",
	} {
		if page := get(t, env, "/admin/default/repositories?"+query); !strings.Contains(page, want) {
			t.Errorf("%s does not show %q", query, want)
		}
	}
}

func TestEveryListIsPagedAndItsFilterReachesPastThePage(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	store, err := env.DB.BlobStoreByName(ctx, env.Org.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	// 26 more of each, named so the last sorts on the second page.
	for i := 1; i <= 26; i++ {
		n := fmt.Sprintf("%02d", i)
		if _, err := env.DB.CreateRepository(ctx, meta.Repository{OrganizationID: env.Org.ID, Name: "repo-" + n, Format: "raw", Type: meta.Hosted, BlobStoreID: store.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := env.DB.CreateBlobStore(ctx, meta.BlobStore{OrganizationID: env.Org.ID, Name: "store-" + n, Type: "file", Config: []byte(`{"path": "/store"}`)}); err != nil {
			t.Fatal(err)
		}
		id, err := env.Auth.CreateUser(ctx, "user-"+n, "user-password-long", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.DB.SetMembership(ctx, id, env.Org.ID, meta.OrgMember); err != nil {
			t.Fatal(err)
		}
		if _, err := env.DB.CreateOrganization(ctx, meta.Organization{Slug: "org-" + n, Name: "Org " + n}); err != nil {
			t.Fatal(err)
		}
	}
	// noun is the singular, as a filter finding one row counts it.
	for _, list := range []struct{ path, noun, last string }{
		{"/admin/default/repositories", "repository", "repo-26"},
		{"/admin/default/blob-stores", "blob store", "store-26"},
		{"/admin/default/members", "member", "user-26"},
		{"/platform/organizations", "organization", "org-26"},
		{"/platform/users", "user", "user-26"},
	} {
		first := get(t, env, list.path)
		if !strings.Contains(first, "Showing 1 to 25 of ") || strings.Contains(first, list.last+"<") || !strings.Contains(first, `href="?page=2"`) {
			t.Errorf("%s: the first page does not show 25 %s and a link to the second, or shows %s", list.path, list.noun, list.last)
		}
		if found := get(t, env, list.path+"?q="+strings.ToUpper(list.last)); !strings.Contains(found, "Showing 1 to 1 of 1 "+list.noun+".") || !strings.Contains(found, list.last) {
			t.Errorf("%s: the filter does not find %s, on the second page unfiltered", list.path, list.last)
		}
		if past := get(t, env, list.path+"?page=99"); !strings.Contains(past, "Showing 26 to ") || !strings.Contains(past, list.last) || !strings.Contains(past, `href="?page=1"`) {
			t.Errorf("%s: a page past the last does not show the last one", list.path)
		}
	}
}

func TestARepositoryIsCreatedStepByStep(t *testing.T) {
	env := newEnv(t)
	if page := get(t, env, "/admin/default/create/repository"); !strings.Contains(page, `href="/admin/default/create/repository?format=raw"`) {
		t.Error("the first step does not offer the formats")
	}
	if page := get(t, env, "/admin/default/create/repository?format=raw"); !strings.Contains(page, `href="/admin/default/create/repository?format=raw&amp;type=proxy"`) {
		t.Error("the second step does not offer the types")
	}
	// The test server serves raw only, which has no public registry to proxy.
	if page := get(t, env, "/admin/default/create/repository?format=raw"); strings.Contains(page, `id="quick-start"`) {
		t.Error("a quick start is offered without a format to set up")
	}
	// The default index max age, a day, comes in days.
	if page := get(t, env, "/admin/default/create/repository?format=raw&type=proxy"); !strings.Contains(page, `name="remote_url"`) || !strings.Contains(page, `name="metadata_max_age" type="number" min="0" value="1"`) || !strings.Contains(page, `<option value="days" selected>days</option>`) {
		t.Error("the proxy step does not ask for the remote and the index max age, a day by default")
	}
	if page := get(t, env, "/admin/default/create/repository?format=nope&type=proxy"); strings.Contains(page, `name="remote_url"`) {
		t.Error("an unknown format reaches the settings")
	}

	redirected(t, post(t, env, "/admin/default/repositories", url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age": {"90"}, "metadata_max_age_unit": {"minutes"}, "cleanup_unused_days": {"30"}}), "/admin/default/repositories/mirror", "created")
	// The pages set no cleanup, which waits for a fuller policy: a cleanup field sent anyway is ignored.
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror")
	if err != nil || repo.MetadataMaxAge != 90*time.Minute || repo.CleanupUnusedDays != 0 {
		t.Errorf("created = %+v, %v", repo, err)
	}
	redirected(t, post(t, env, "/admin/default/repositories", url.Values{"name": {"both"}, "format": {"raw"}, "type": {"group"}, "blob_store": {"default"}, "members": {"public, mirror"}}), "/admin/default/repositories/both", "created")

	refused := post(t, env, "/admin/default/repositories", url.Values{"name": {"Bad Name"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}})
	if refused.Status != http.StatusBadRequest || !strings.Contains(refused.Body, "must match") || !strings.Contains(refused.Body, `value="Bad Name"`) {
		t.Errorf("invalid name = %d, want the form again with the reason and the name typed", refused.Status)
	}
	if r := post(t, env, "/admin/default/repositories", url.Values{"name": {"x"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age": {"4611686018427387904"}, "metadata_max_age_unit": {"hours"}}); r.Status != http.StatusBadRequest {
		t.Errorf("max age overflowing a duration = %d, want 400", r.Status)
	}
	if r := post(t, env, "/admin/default/repositories", url.Values{"name": {"x"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age": {"1"}, "metadata_max_age_unit": {"weeks"}}); r.Status != http.StatusBadRequest {
		t.Errorf("unknown unit = %d, want 400", r.Status)
	}
	if r := post(t, env, "/admin/default/repositories", url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}}); r.Status != http.StatusConflict {
		t.Errorf("duplicate = %d, want 409", r.Status)
	}
	if r := post(t, env, "/admin/default/starter", url.Values{"format": {"maven2"}, "blob_store": {"default"}}); r.Status != http.StatusBadRequest {
		t.Errorf("starter for an unserved format = %d, want 400", r.Status)
	}
}

func TestTheUploadLimitOfAHostedRepositoryIsSetInReadableSizes(t *testing.T) {
	env := newEnv(t)
	if page := get(t, env, "/admin/default/create/repository?format=raw&type=hosted"); !strings.Contains(page, `name="max_upload"`) ||
		!strings.Contains(page, "1.0 GiB") {
		t.Error("the hosted form does not offer the upload limit with its 1 GiB default")
	}
	if page := get(t, env, "/admin/default/create/repository?format=raw&type=proxy"); strings.Contains(page, `name="max_upload"`) {
		t.Error("a proxy, which takes no upload, is offered an upload limit")
	}
	redirected(t, post(t, env, "/admin/default/repositories", url.Values{"name": {"limited"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}, "max_upload": {"500MiB"}}),
		"/admin/default/repositories/limited", "created")
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "limited")
	if err != nil || repo.MaxUploadBytes != 500<<20 {
		t.Fatalf("created = %+v, %v; want a 500 MiB limit", repo, err)
	}
	if page := get(t, env, "/admin/default/repositories/limited"); !strings.Contains(page, `value="500MiB"`) {
		t.Error("the page does not show the limit as it was typed")
	}
	if r := post(t, env, "/admin/default/repositories/limited", url.Values{"type": {"hosted"}, "max_upload": {"2GB"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a size in decimal gigabytes = %d, want 400", r.Status)
	}
	redirected(t, post(t, env, "/admin/default/repositories/limited", url.Values{"max_upload": {""}}), "/admin/default/repositories/limited", "saved")
	if repo, err = env.DB.RepositoryByName(t.Context(), env.Org.ID, "limited"); err != nil || repo.MaxUploadBytes != 0 {
		t.Errorf("emptied = %+v, %v; want the default back", repo, err)
	}
}

func TestARepositoryIsChangedFromItsPage(t *testing.T) {
	env := newEnv(t)
	created := redirected(t, post(t, env, "/admin/default/repositories", url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"}, "metadata_max_age": {"90"}, "metadata_max_age_unit": {"minutes"}}), "/admin/default/repositories/mirror", "created")
	page := getWith(t, env, "/admin/default/repositories/mirror", created)
	// Shown in the largest unit holding it whole, so saving the page unchanged keeps it.
	if !strings.Contains(page, `value="90"`) || !strings.Contains(page, `<option value="minutes" selected>minutes</option>`) || !strings.Contains(page, "Created.") {
		t.Errorf("the page does not show 90 minutes and the confirmation: %s", page)
	}
	// A cleanup set through the API is shown, and kept by a page that does not set it.
	repo, _ := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror")
	repo.CleanupUnusedDays = 30
	if err := env.DB.UpdateRepository(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	if page := get(t, env, "/admin/default/repositories/mirror"); !strings.Contains(page, "files unused for 30 days are deleted") || strings.Contains(page, `name="cleanup_unused_days"`) {
		t.Error("the page does not show the cleanup set through the API, or offers to change it")
	}
	redirected(t, post(t, env, "/admin/default/repositories/mirror", url.Values{"remote_url": {"https://example.com/"}, "metadata_max_age": {"90"}, "metadata_max_age_unit": {"minutes"}, "anonymous_read": {"on"}, "cleanup_unused_days": {"7"}}), "/admin/default/repositories/mirror", "saved")
	repo, _ = env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror")
	if repo.RemoteURL != "https://example.com/" || repo.MetadataMaxAge != 90*time.Minute || !repo.AnonymousRead || repo.CleanupUnusedDays != 30 {
		t.Errorf("after saving = %+v, want the cleanup of 30 days kept", repo)
	}
	if r := post(t, env, "/admin/default/repositories/nope", nil); r.Status != http.StatusNotFound {
		t.Errorf("an unknown repository = %d, want 404", r.Status)
	}

	redirected(t, post(t, env, "/admin/default/repositories/all/members", url.Values{"members": {"public"}}), "/admin/default/repositories/all", "members")
	if page := get(t, env, "/admin/default/repositories/all"); !strings.Contains(page, `value="public"`) {
		t.Error("the group does not list its new members")
	}
	if r := post(t, env, "/admin/default/repositories/all/members", url.Values{"members": {"nope"}}); r.Status != http.StatusBadRequest && r.Status != http.StatusConflict {
		t.Errorf("an unknown member = %d, want a refusal", r.Status)
	}
}

func TestPermissionsAreGrantedAndRevokedFromTheRepositoryPage(t *testing.T) {
	env := newEnv(t)
	devReads := func() int {
		env.User, env.Password = "dev", "dev-password"
		defer func() {
			env.User, env.Password = "admin", coretest.AdminPassword
		}()
		return env.Do(t, http.MethodGet, "/repository/default/private/readme.txt", nil, nil).Status
	}
	if page := get(t, env, "/admin/default/repositories/private"); !strings.Contains(page, "<option>dev</option>") || strings.Contains(page, "<option>admin</option>") {
		t.Error("the grant form does not offer the users, administrators left out")
	}
	redirected(t, post(t, env, "/admin/default/repositories/private/permissions", url.Values{"username": {"dev"}, "permission": {"read"}}), "/admin/default/repositories/private", "permission")
	if got := devReads(); got != http.StatusOK {
		t.Errorf("after grant = %d, want 200", got)
	}
	// Listed without a link: the accounts are the platform's, not the organization administrator's.
	if page := get(t, env, "/admin/default/repositories/private"); !strings.Contains(page, "<td>dev</td>") || strings.Contains(page, `href="/platform/users/dev"`) {
		t.Error("the permission is not listed, or links to the platform's account page")
	}
	redirected(t, post(t, env, "/admin/default/repositories/private/permissions", url.Values{"username": {"dev"}, "permission": {"none"}}), "/admin/default/repositories/private", "permission")
	if got := devReads(); got != http.StatusForbidden {
		t.Errorf("after revoke = %d, want 403", got)
	}
}

func TestASuccessLeavesAfterFiveSecondsAndAnErrorAfterThirty(t *testing.T) {
	env := newEnv(t)
	deleted := redirected(t, post(t, env, "/admin/default/repositories/public/delete", nil), "/admin/default/repositories", "deleted")
	done := getWith(t, env, "/admin/default/repositories", deleted)
	if !strings.Contains(done, `data-autohide="5000"`) || !strings.Contains(done, "Deleted.") || !strings.Contains(done, `class="btn-close`) || !strings.Contains(done, `class="toast-progress bg-green"`) {
		t.Error("a success is not a toast leaving after 5 seconds, with its cross and its bar")
	}
	if strings.Count(done, `class="toast `) != 1 {
		t.Error("a page without an error shows another toast than its confirmation")
	}
	refused := post(t, env, "/admin/default/repositories", url.Values{"name": {"Bad Name"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}})
	if !strings.Contains(refused.Body, `data-autohide="30000"`) || !strings.Contains(refused.Body, "must match") || strings.Contains(refused.Body, "alert-danger") {
		t.Error("an error is not a toast leaving after 30 seconds")
	}
}

func TestADestructiveFormAsksThroughThePageDialog(t *testing.T) {
	env := newEnv(t)
	page := get(t, env, "/admin/default/repositories/private")
	if !strings.Contains(page, `id="confirm-dialog"`) || !strings.Contains(page, `id="confirm-accept"`) {
		t.Error("the page carries no confirmation dialog")
	}
	if !strings.Contains(page, `action="/admin/default/repositories/private/delete" data-confirm="Delete the repository private`) {
		t.Error("the deletion form does not ask before deleting")
	}
}

func TestADeletedRepositoryLeavesItsGroups(t *testing.T) {
	env := newEnv(t)
	page := get(t, env, "/admin/default/repositories/private")
	if !strings.Contains(page, `<a href="/admin/default/repositories/all">all</a>`) || !strings.Contains(page, "It leaves the groups all.") {
		t.Errorf("the page does not say the repository leaves the group all: %s", page)
	}
	deleted := redirected(t, post(t, env, "/admin/default/repositories/private/delete", nil), "/admin/default/repositories", "deleted")
	if r := env.Do(t, http.MethodGet, "/admin/default/repositories/private", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the deleted repository = %d, want 404", r.Status)
	}
	if page := get(t, env, "/admin/default/repositories/all"); !strings.Contains(page, `name="members" value="public"`) {
		t.Error("the group still lists the deleted repository, or lost its other member")
	}
	if page := getWith(t, env, "/admin/default/repositories", deleted); !strings.Contains(page, "Deleted.") || !strings.Contains(page, "Showing 1 to 2 of 2 repositories.") {
		t.Error("the list does not confirm the deletion")
	}
}

func TestBlobStoresAreCreatedChangedAndDeletedFromTheirPages(t *testing.T) {
	env := newEnv(t)
	if page := get(t, env, "/admin/default/create/blob-store"); !strings.Contains(page, `href="/admin/default/create/blob-store?type=s3"`) {
		t.Error("the first step does not offer the types")
	}
	redirected(t, post(t, env, "/admin/default/blob-stores", url.Values{"name": {"disk"}, "type": {"file"}, "path": {"disk"}}), "/admin/default/blob-stores/disk", "created")
	if r := post(t, env, "/admin/default/blob-stores", url.Values{"name": {"out"}, "type": {"file"}, "path": {"../acme/disk"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a path out of the organization's folder = %d, want 400", r.Status)
	}
	redirected(t, post(t, env, "/admin/default/blob-stores", url.Values{"name": {"bucket"}, "type": {"s3"}, "endpoint": {"s3.example.org"}, "bucket": {"b"}, "prefix": {"p/"}, "access_key": {"id"}, "secret_key": {"TOPSECRET"}}), "/admin/default/blob-stores/bucket", "created")
	if r := post(t, env, "/admin/default/blob-stores", url.Values{"name": {"nobucket"}, "type": {"s3"}, "endpoint": {"s3.example.org"}, "secret_key": {"TOPSECRET"}}); r.Status != http.StatusBadRequest || strings.Contains(r.Body, "TOPSECRET") || !strings.Contains(r.Body, `value="nobucket"`) {
		t.Errorf("an s3 store without bucket = %d, want the form again without the secret", r.Status)
	}

	page := get(t, env, "/admin/default/blob-stores/bucket")
	if strings.Contains(page, "TOPSECRET") || !strings.Contains(page, "<code>s3.example.org</code>") || !strings.Contains(page, "<code>p/</code>") {
		t.Errorf("the page shows the secret or misses the location: %s", page)
	}
	if list := get(t, env, "/admin/default/blob-stores"); !strings.Contains(list, "s3.example.org/b/p") || strings.Contains(list, "TOPSECRET") {
		t.Error("the list misses the location or shows the secret")
	}
	redirected(t, post(t, env, "/admin/default/blob-stores/bucket", url.Values{"region": {"eu"}, "access_key": {"id2"}}), "/admin/default/blob-stores/bucket", "saved")
	stored, _ := env.DB.BlobStoreByName(t.Context(), env.Org.ID, "bucket")
	var config map[string]any
	if err := json.Unmarshal(stored.Config, &config); err != nil {
		t.Fatal(err)
	}
	if config["region"] != "eu" || config["access_key"] != "id2" || config["secret_key"] != "TOPSECRET" || config["bucket"] != "b" {
		t.Errorf("after saving = %v, want the new settings, the secret and the location kept", config)
	}
	if r := post(t, env, "/admin/default/blob-stores/disk", url.Values{"region": {"eu"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a file store = %d, want 400", r.Status)
	}

	refused := post(t, env, "/admin/default/blob-stores/default/delete", nil)
	if refused.Status != http.StatusConflict || !strings.Contains(refused.Body, "used by") {
		t.Errorf("a blob store in use = %d, want 409 naming its repositories", refused.Status)
	}
	redirected(t, post(t, env, "/admin/default/blob-stores/bucket/delete", nil), "/admin/default/blob-stores", "deleted")
	if r := env.Do(t, http.MethodGet, "/admin/default/blob-stores/bucket", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the deleted blob store = %d, want 404", r.Status)
	}
}

func TestUsersAreCreatedChangedAndDeletedFromTheirPages(t *testing.T) {
	env := newEnv(t)
	redirected(t, post(t, env, "/platform/users", url.Values{"username": {"ops"}, "password": {"ops-password-long"}}), "/platform/users/ops", "created")
	if r := post(t, env, "/platform/users", url.Values{"username": {"ops"}, "password": {"ops-password-long"}}); r.Status != http.StatusConflict {
		t.Errorf("duplicate user = %d, want 409", r.Status)
	}
	if r := post(t, env, "/platform/users", url.Values{"username": {"short"}, "password": {"short"}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, `value="short"`) || strings.Contains(r.Body, `value="short" required minlength`) {
		t.Errorf("short password = %d, want the form again with the name but not the password", r.Status)
	}
	if list := get(t, env, "/platform/users"); !strings.Contains(list, `href="/platform/users/ops"`) {
		t.Error("the new user is not listed")
	}

	redirected(t, post(t, env, "/platform/users/ops", url.Values{"admin": {"on"}, "password": {"another-password-long"}}), "/platform/users/ops", "saved")
	env.User, env.Password = "ops", "another-password-long"
	get(t, env, "/platform/users")
	env.User, env.Password = "admin", coretest.AdminPassword

	redirected(t, post(t, env, "/platform/users/ops/delete", nil), "/platform/users", "deleted")
	if r := env.Do(t, http.MethodGet, "/platform/users/ops", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the deleted user = %d, want 404", r.Status)
	}
	refused := post(t, env, "/platform/users/admin/delete", nil)
	if refused.Status != http.StatusConflict || !strings.Contains(refused.Body, "last platform administrator") {
		t.Errorf("the last administrator = %d, want 409 saying why", refused.Status)
	}
}

func TestAnAdministratorsFormsCannotBePostedFromAnotherSite(t *testing.T) {
	env := newEnv(t)
	crossSite := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"cross-site"}}
	for _, path := range []string{"/admin/default/repositories/private/delete", "/platform/users", "/admin/default/blob-stores/default", "/admin/default/repositories/private/permissions"} {
		if r := env.Do(t, http.MethodPost, path, strings.NewReader("username=evil&password=evil-password-long&admin=on&permission=write"), crossSite); r.Status != http.StatusForbidden {
			t.Errorf("cross-site POST %s as an administrator = %d, want 403", path, r.Status)
		}
	}
	if _, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "private"); err != nil {
		t.Errorf("a cross-site form deleted the repository: %v", err)
	}
	if _, err := env.Auth.UserByName(t.Context(), "evil"); err == nil {
		t.Error("a cross-site form created a user")
	}
}

func TestAConfirmationIsShownOnceAndOnlyAKnownOne(t *testing.T) {
	env := newEnv(t)
	first := env.Do(t, http.MethodGet, "/platform/users", nil, http.Header{"Cookie": {"alvenia_done=created"}})
	if !strings.Contains(first.Body, "Created.") || !strings.Contains(first.Header.Get("Set-Cookie"), "alvenia_done=; Path=/; Max-Age=0") {
		t.Errorf("the confirmation is missing, or not taken back: %q", first.Header.Get("Set-Cookie"))
	}
	if page := getWith(t, env, "/platform/users", http.Header{"Cookie": {"alvenia_done=Call0800"}}); strings.Contains(page, "0800") || strings.Contains(page, `class="toast`) {
		t.Error("the page shows a confirmation the cookie wrote")
	}
	if page := get(t, env, "/platform/users?done=created"); strings.Contains(page, `class="toast`) {
		t.Error("the address still makes the page confirm something")
	}
}

func TestThePlatformCreatesAnOrganizationAndNamesItsAdministrator(t *testing.T) {
	env := newEnv(t)
	// Its slug sorts after default, where dev is a member only: the administration opens on treasury all the same.
	redirected(t, post(t, env, "/platform/organizations", url.Values{"slug": {"treasury"}, "name": {"Treasury"}}), "/platform/organizations", "created")
	if r := post(t, env, "/platform/organizations", url.Values{"slug": {"Bad Slug"}, "name": {"x"}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, `value="x"`) {
		t.Errorf("a bad slug = %d, want 400 with the form kept", r.Status)
	}
	redirected(t, post(t, env, "/platform/organizations/treasury/administrators", url.Values{"username": {"dev"}}), "/platform/organizations", "saved")
	if page := get(t, env, "/platform/organizations"); !strings.Contains(page, `action="/platform/organizations/treasury/administrators/dev/delete"`) {
		t.Error("the list does not show treasury's administrator")
	}
	// The platform administrator does not reach treasury's repositories by naming its administrator.
	if r := env.Do(t, http.MethodGet, "/admin/treasury/repositories", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the platform administrator reading treasury's repositories = %d, want 404", r.Status)
	}

	env.User, env.Password = "dev", "dev-password"
	redirected(t, env.Do(t, http.MethodGet, "/admin/", nil, nil), "/admin/treasury/repositories", "")
	// A root organization has no blob store but its own: default's is neither offered nor accepted.
	if page := get(t, env, "/admin/treasury/create/repository?format=raw&type=hosted"); strings.Contains(page, `>default</option>`) || !strings.Contains(page, "create one") {
		t.Error("treasury is offered default's blob store")
	}
	if r := post(t, env, "/admin/treasury/repositories", url.Values{"name": {"files"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}}); r.Status != http.StatusBadRequest {
		t.Errorf("treasury storing in default's blob store = %d, want 400", r.Status)
	}
	redirected(t, post(t, env, "/admin/treasury/blob-stores", url.Values{"name": {"disk"}, "type": {"file"}, "path": {"disk"}}), "/admin/treasury/blob-stores/disk", "created")
	redirected(t, post(t, env, "/admin/treasury/repositories", url.Values{"name": {"files"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"disk"}}), "/admin/treasury/repositories/files", "created")
	if page := get(t, env, "/admin/treasury/blob-stores"); !strings.Contains(page, `href="/admin/treasury/blob-stores/disk"`) || strings.Contains(page, ">default<") {
		t.Error("treasury's blob stores do not show its own alone")
	}
	if page := get(t, env, "/admin/treasury/repositories"); !strings.Contains(page, `href="/admin/treasury/repositories/files"`) || strings.Contains(page, "private") {
		t.Error("treasury's list does not show its own repository alone")
	}

	env.User, env.Password = "admin", coretest.AdminPassword
	if r := post(t, env, "/platform/organizations/treasury/delete", nil); r.Status != http.StatusConflict {
		t.Errorf("deleting treasury with a repository = %d, want 409", r.Status)
	}
	redirected(t, post(t, env, "/platform/organizations/treasury/administrators/dev/delete", nil), "/platform/organizations", "deleted")
	env.User, env.Password = "dev", "dev-password"
	if r := env.Do(t, http.MethodGet, "/admin/treasury/repositories", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("dev once taken out of treasury = %d, want 404", r.Status)
	}
}

func TestABlobStoreIsSharedFromItsPageAndAWithdrawalNamesWhatItLeaves(t *testing.T) {
	env := newEnv(t)
	redirected(t, post(t, env, "/platform/organizations", url.Values{"slug": {"treasury"}, "name": {"Treasury"}, "parent": {"default"}}), "/platform/organizations", "created")
	page := get(t, env, "/admin/default/blob-stores/default")
	if !strings.Contains(page, `name="sharing" value="none" checked`) || !strings.Contains(page, `name="organizations" value="treasury"`) {
		t.Error("the sharing card does not start unshared, offering the treasury")
	}
	redirected(t, post(t, env, "/admin/default/blob-stores/default/sharing", url.Values{"sharing": {"selected"}, "organizations": {"treasury"}}), "/admin/default/blob-stores/default", "saved")
	if page := get(t, env, "/admin/default/blob-stores/default"); !strings.Contains(page, `value="treasury" checked`) {
		t.Error("the treasury is not shown as chosen")
	}
	redirected(t, post(t, env, "/admin/treasury/repositories", url.Values{"name": {"files"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}}), "/admin/treasury/repositories/files", "created")

	stranded := redirected(t, post(t, env, "/admin/default/blob-stores/default/sharing", url.Values{"sharing": {"none"}, "organizations": {"treasury"}}), "/admin/default/blob-stores/default", "stranded")
	if page := getWith(t, env, "/admin/default/blob-stores/default", stranded); !strings.Contains(page, "without leave") || !strings.Contains(page, `<a href="/admin/treasury/repositories/files"><code>treasury/files</code></a>`) {
		t.Error("the withdrawal does not warn about treasury/files")
	}
	if r := post(t, env, "/admin/default/blob-stores/default/sharing", url.Values{"sharing": {"selected"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a selection naming none = %d, want 400", r.Status)
	}
}

func TestQuickStartLeadsToItsFormInTheAdministeredOrganization(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	acme, err := env.DB.CreateOrganization(ctx, meta.Organization{Slug: "acme", Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := env.Auth.CreateUser(ctx, "ann", "ann-password-long", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.DB.SetMembership(ctx, id, acme.ID, meta.OrgAdmin); err != nil {
		t.Fatal(err)
	}
	// Nothing anonymous either, so that ann reads no repository.
	if _, err := env.Pool.Exec(ctx, `UPDATE repositories SET anonymous_read = false`); err != nil {
		t.Fatal(err)
	}
	env.User, env.Password = "ann", "ann-password-long"
	if page := get(t, env, "/"); !strings.Contains(page, `href="/admin/acme/create/repository#quick-start"`) {
		t.Error("Quick start does not lead to the form of acme, the organization ann administers")
	}
}

func TestAnAccountInNoOrganizationIsToldWhyItCannotCreateAToken(t *testing.T) {
	env := newEnv(t)
	if _, err := env.Auth.CreateUser(context.Background(), "loner", "loner-password-long", false); err != nil {
		t.Fatal(err)
	}
	env.User, env.Password = "loner", "loner-password-long"
	page := get(t, env, "/tokens")
	if !strings.Contains(page, "No organization yet") || strings.Contains(page, `action="/tokens"`) {
		t.Error("an account in no organization is offered a form it cannot submit")
	}
}

func TestTheAdministrationOpensOnThePlatformForItsAdministratorAlone(t *testing.T) {
	env := newEnv(t)
	redirected(t, post(t, env, "/platform/users", url.Values{"username": {"root"}, "password": {"root-password-long"}, "admin": {"on"}}), "/platform/users/root", "created")
	env.User, env.Password = "root", "root-password-long"
	redirected(t, env.Do(t, http.MethodGet, "/admin/", nil, nil), "/platform/organizations", "")
	env.User, env.Password = "dev", "dev-password"
	if r := env.Do(t, http.MethodGet, "/admin/", nil, nil); r.Status != http.StatusForbidden {
		t.Errorf("a member administering nothing = %d, want 403", r.Status)
	}
}

func TestAnAdministratorManagesTheMembersOfTheirOrganization(t *testing.T) {
	env := newEnv(t)
	page := get(t, env, "/admin/default/members")
	if !strings.Contains(page, ">admin<") || !strings.Contains(page, ">dev<") {
		t.Error("the members page does not list admin and dev")
	}
	if r := post(t, env, "/admin/default/members", url.Values{"username": {"dev"}, "role": {"owner"}}); r.Status != http.StatusBadRequest {
		t.Errorf("an unknown role = %d, want 400", r.Status)
	}
	redirected(t, post(t, env, "/admin/default/members", url.Values{"username": {"dev"}, "role": {"admin"}}), "/admin/default/members", "saved")
	env.User, env.Password = "dev", "dev-password"
	get(t, env, "/admin/default/repositories")

	env.User, env.Password = "admin", coretest.AdminPassword
	redirected(t, post(t, env, "/admin/default/members/dev/delete", nil), "/admin/default/members", "deleted")
	env.User, env.Password = "dev", "dev-password"
	if r := env.Do(t, http.MethodGet, "/admin/default/repositories", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("dev once removed = %d, want 404", r.Status)
	}
}

func TestAnAccountIsDisabledAndEnabledFromItsPage(t *testing.T) {
	env := newEnv(t)
	redirected(t, post(t, env, "/platform/users", url.Values{"username": {"ops"}, "password": {"ops-password-long"}}), "/platform/users/ops", "created")
	redirected(t, post(t, env, "/platform/users/ops", url.Values{"disabled": {"on"}}), "/platform/users/ops", "saved")
	if page := get(t, env, "/platform/users/ops"); !strings.Contains(page, `name="disabled" type="checkbox" checked`) || !strings.Contains(page, ">disabled</span>") {
		t.Error("the page of a disabled account does not show it")
	}
	if list := get(t, env, "/platform/users"); !strings.Contains(list, ">disabled</span>") {
		t.Error("the list does not show the disabled account")
	}
	env.User, env.Password = "ops", "ops-password-long"
	if r := env.Do(t, http.MethodGet, "/platform/users", nil, nil); r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Location"), "/login") {
		t.Errorf("a disabled account = %d to %q, want sent to sign in", r.Status, r.Header.Get("Location"))
	}
	env.User, env.Password = "admin", coretest.AdminPassword
	if r := post(t, env, "/platform/users/admin", url.Values{"admin": {"on"}, "disabled": {"on"}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "your own account") {
		t.Errorf("disabling one's own account = %d, want 400 saying why", r.Status)
	}
	redirected(t, post(t, env, "/platform/users/ops", nil), "/platform/users/ops", "saved")
	env.User, env.Password = "ops", "ops-password-long"
	if r := env.Do(t, http.MethodGet, "/", nil, nil); r.Status != http.StatusOK {
		t.Errorf("the account enabled again = %d, want 200", r.Status)
	}
}
