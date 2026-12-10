// SPDX-License-Identifier: EUPL-1.2

package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
)

func TestABlobStoreIsReadChangedAndDeleted(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "s3", "type": "s3", "config": {"endpoint": "s3.example.org", "bucket": "b", "prefix": "p/", "region": "us", "access_key": "id", "secret_key": "TOPSECRET", "insecure": true}}`, http.StatusCreated)
	if body := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/s3", "", http.StatusOK); strings.Contains(body, "TOPSECRET") || !strings.Contains(body, `"bucket":"b"`) {
		t.Errorf("read = %s, want the bucket and no secret", body)
	}

	// Every setting is replaced, except the secret, kept when left out; where the data lives never moves.
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/blob-stores/s3", `{"region": "eu", "access_key": "id2"}`, http.StatusOK)
	stored := storedConfig(t, env, "s3")
	want := map[string]any{"endpoint": "s3.example.org", "bucket": "b", "prefix": "p/", "region": "eu", "access_key": "id2", "secret_key": "TOPSECRET"}
	if len(stored) != len(want) {
		t.Errorf("stored = %v, want %v", stored, want)
	}
	for k, v := range want {
		if stored[k] != v {
			t.Errorf("stored %s = %v, want %v", k, stored[k], v)
		}
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/blob-stores/s3", `{"secret_key": "NEWSECRET"}`, http.StatusOK)
	if got := storedConfig(t, env, "s3")["secret_key"]; got != "NEWSECRET" {
		t.Errorf("secret after change = %v", got)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/blob-stores/s3", `{"bucket": "other"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/blob-stores/default", `{"region": "eu"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/blob-stores/nope", `{}`, http.StatusNotFound)

	// A store in use, by a repository or by blobs a deleted repository left, stays.
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/blob-stores/default", "", http.StatusConflict)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "local", "type": "file", "config": {"path": "local"}}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "tmp", "format": "raw", "type": "hosted", "blob_store": "local"}`, http.StatusCreated)
	if r := env.Do(t, http.MethodPut, "/repository/default/tmp/file", strings.NewReader("x"), nil); r.Status != http.StatusCreated {
		t.Fatalf("upload = %d", r.Status)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/tmp", "", http.StatusNoContent)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/blob-stores/local", "", http.StatusConflict)

	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/blob-stores/s3", "", http.StatusNoContent)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/s3", "", http.StatusNotFound)
	if _, err := env.DB.BlobStoreByName(ctx, env.Org.ID, "s3"); err == nil {
		t.Error("the deleted store is still recorded")
	}
}

func storedConfig(
	t *testing.T,
	env *coretest.Env,
	name string,
) map[string]any {
	t.Helper()
	s, err := env.DB.BlobStoreByName(context.Background(), env.Org.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(s.Config, &config); err != nil {
		t.Fatal(err)
	}
	return config
}

func TestARepositoryChangesItsSettingsButNotWhatItIs(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "mirror", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["files", "mirror"]}`, http.StatusCreated)

	var v repositoryView
	read := func(body string) repositoryView {
		t.Helper()
		var r repositoryView
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if v = read(call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files", "", http.StatusOK)); v.MaxUploadBytes != 0 || v.UploadLimitBytes != 1<<30 {
		t.Errorf("a new hosted raw repository = %+v, want the 1 GiB default", v)
	}
	v = read(call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files", `{"type": "hosted", "anonymous_read": true, "cleanup_unused_days": 30, "max_upload_bytes": 1048576}`, http.StatusOK))
	if !v.AnonymousRead || v.CleanupUnusedDays != 30 || v.BlobStore != "default" || v.MaxUploadBytes != 1<<20 || v.UploadLimitBytes != 1<<20 {
		t.Errorf("hosted after update = %+v", v)
	}
	// A setting left out goes back to its default.
	v = read(call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files", `{"type": "hosted"}`, http.StatusOK))
	if v.AnonymousRead || v.CleanupUnusedDays != 0 || v.MaxUploadBytes != 0 || v.UploadLimitBytes != 1<<30 {
		t.Errorf("hosted after reset = %+v", v)
	}
	if v = read(call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/mirror", "", http.StatusOK)); v.UploadLimitBytes != 0 {
		t.Errorf("a proxy, which takes no upload = %+v, want no upload limit", v)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/mirror",
		`{"type": "proxy", "remote_url": "https://example.org/", "max_upload_bytes": 1024}`, http.StatusBadRequest)
	v = read(call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/mirror", `{"type": "proxy", "remote_url": "https://example.com/", "metadata_max_age_seconds": 120}`, http.StatusOK))
	if v.RemoteURL != "https://example.com/" || v.MetadataMaxAgeSeconds != 120 {
		t.Errorf("proxy after update = %+v", v)
	}
	v = read(call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/all", `{"type": "group", "anonymous_read": true}`, http.StatusOK))
	if !v.AnonymousRead || strings.Join(v.Members, ",") != "files,mirror" {
		t.Errorf("group after update = %+v, its members must stay", v)
	}

	for name, body := range map[string]string{
		"another type":     `{"type": "proxy", "remote_url": "https://example.org/"}`,
		"its blob store":   `{"type": "hosted", "blob_store": "default"}`,
		"its name":         `{"type": "hosted", "name": "renamed"}`,
		"a bad cleanup":    `{"type": "hosted", "cleanup_unused_days": 36501}`,
		"a negative limit": `{"type": "hosted", "max_upload_bytes": -1}`,
		"no type":          `{"anonymous_read": true}`,
		"group membership": `{"type": "group", "members": ["files"]}`,
	} {
		path := "/api/v1beta/organizations/default/repositories/files"
		if strings.Contains(body, "group") {
			path = "/api/v1beta/organizations/default/repositories/all"
		}
		if r := env.Do(t, http.MethodPut, path, strings.NewReader(body), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusBadRequest {
			t.Errorf("changing %s = %d %s, want 400", name, r.Status, r.Body)
		}
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/mirror", `{"type": "proxy", "remote_url": "ftp://example.org/"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/nope", `{"type": "hosted"}`, http.StatusNotFound)
}

func TestPermissionsAreListedAndRead(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	for _, u := range []string{"ops", "dev"} {
		call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "`+u+`", "password": "a-long-password"}`, http.StatusCreated)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "read"}`, http.StatusNotFound)
	for _, u := range []string{"ops", "dev"} {
		join(t, env, u)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "read"}`, http.StatusNoContent)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/ops", `{"permission": "write"}`, http.StatusNoContent)

	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions", "", http.StatusOK); got != `[{"permission":"read","username":"dev"},{"permission":"write","username":"ops"}]`+"\n" {
		t.Errorf("list = %s", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions/ops", "", http.StatusOK); !strings.Contains(got, `"permission":"write"`) {
		t.Errorf("ops = %s", got)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/files/permissions/dev", "", http.StatusNoContent)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions/dev", "", http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/nope/permissions", "", http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions/nobody", "", http.StatusNotFound)
}

func TestAUserIsReadChangedAndDeleted(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	join(t, env, "dev")
	if got := call(t, env, http.MethodGet, "/api/v1beta/users/dev", "", http.StatusOK); !strings.Contains(got, `"admin":false`) {
		t.Errorf("dev = %s", got)
	}
	if got := call(t, env, http.MethodPut, "/api/v1beta/users/dev", `{"admin": true}`, http.StatusOK); !strings.Contains(got, `"admin":true`) {
		t.Errorf("dev promoted = %s", got)
	}
	call(t, env, http.MethodPut, "/api/v1beta/users/dev", `{"admin": false, "password": "short"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/users/dev", `{"admin": false, "password": "dev-new-password"}`, http.StatusOK)

	env.User, env.Password = "dev", "dev-password-long"
	call(t, env, http.MethodGet, "/api/v1beta/me/tokens", "", http.StatusUnauthorized)
	env.Password = "dev-new-password"
	call(t, env, http.MethodGet, "/api/v1beta/me/tokens", "", http.StatusOK)
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "ci", "organization": "default"}`, http.StatusCreated)
	// Managing is for administrators only: of the platform, or of the organization, which is otherwise not found.
	call(t, env, http.MethodGet, "/api/v1beta/users/admin", "", http.StatusForbidden)
	call(t, env, http.MethodPut, "/api/v1beta/users/dev", `{"admin": true}`, http.StatusForbidden)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/blob-stores/default", "", http.StatusNotFound)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files", `{"type": "hosted"}`, http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions", "", http.StatusNotFound)

	// A user holding a token and a permission is deleted with them.
	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "read"}`, http.StatusNoContent)
	call(t, env, http.MethodDelete, "/api/v1beta/users/dev", "", http.StatusNoContent)
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files/permissions", "", http.StatusOK); got != "[]\n" {
		t.Errorf("permissions after deleting their holder = %s", got)
	}
	call(t, env, http.MethodGet, "/api/v1beta/users/dev", "", http.StatusNotFound)
	call(t, env, http.MethodDelete, "/api/v1beta/users/dev", "", http.StatusNotFound)

	// The only administrator keeps the role and cannot be deleted, until another one exists.
	call(t, env, http.MethodPut, "/api/v1beta/users/admin", `{"admin": false}`, http.StatusConflict)
	call(t, env, http.MethodDelete, "/api/v1beta/users/admin", "", http.StatusConflict)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "root", "password": "root-password-long", "admin": true}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/users/admin", `{"admin": false}`, http.StatusOK)
}

func TestTokensAreListedAndRevokedByTheirOwner(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	join(t, env, "dev")
	env.User, env.Password = "dev", "dev-password-long"
	var ci struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "ci", "organization": "default"}`, http.StatusCreated)), &ci); err != nil {
		t.Fatal(err)
	}
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "cd", "organization": "default"}`, http.StatusCreated)

	listed := call(t, env, http.MethodGet, "/api/v1beta/me/tokens", "", http.StatusOK)
	var tokens []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(listed), &tokens); err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 2 || tokens[0].Name != "cd" || tokens[1].Name != "ci" || strings.Contains(listed, ci.Token) {
		t.Errorf("list = %s, want cd and ci without their values", listed)
	}

	env.User, env.Password = "admin", coretest.AdminPassword
	if got := call(t, env, http.MethodGet, "/api/v1beta/me/tokens", "", http.StatusOK); got != "[]\n" {
		t.Errorf("the admin sees %s, want only their own tokens", got)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/me/tokens/ci", "", http.StatusNotFound)

	env.User, env.Password = "dev", "dev-password-long"
	call(t, env, http.MethodDelete, "/api/v1beta/me/tokens/ci", "", http.StatusNoContent)
	call(t, env, http.MethodDelete, "/api/v1beta/me/tokens/ci", "", http.StatusNotFound)
	env.User = ""
	if r := env.Do(t, http.MethodGet, "/api/v1beta/me/tokens", nil, http.Header{"Authorization": {"Bearer " + ci.Token}}); r.Status != http.StatusUnauthorized {
		t.Errorf("revoked token = %d, want 401", r.Status)
	}
}

func TestRepositoriesAndBlobStoresTellWhatTheyHold(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["files"]}`, http.StatusCreated)
	// The same content twice: two assets, one blob.
	for _, path := range []string{"a.txt", "b.txt"} {
		if r := env.Do(t, http.MethodPut, "/repository/default/files/"+path, strings.NewReader("12345"), nil); r.Status != http.StatusCreated {
			t.Fatalf("upload %s = %d %s", path, r.Status, r.Body)
		}
	}

	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/files", "", http.StatusOK); !strings.Contains(got, `"usage":{"asset_count":2,"size":10}`) {
		t.Errorf("hosted = %s, want 2 assets of 10 bytes", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/all", "", http.StatusOK); strings.Contains(got, `"usage"`) {
		t.Errorf("group = %s, want no usage", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories", "", http.StatusOK); !strings.Contains(got, `"asset_count":2`) {
		t.Errorf("list = %s, want the usage of files", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/default", "", http.StatusOK); !strings.Contains(got, `"usage":{"blob_count":1,"size":5}`) {
		t.Errorf("blob store = %s, want 1 blob of 5 bytes", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores", "", http.StatusOK); !strings.Contains(got, `"blob_count":1`) {
		t.Errorf("blob store list = %s, want its usage", got)
	}
}
