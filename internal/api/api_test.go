// SPDX-License-Identifier: EUPL-1.2

package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
)

func newEnv(
	t *testing.T,
) *coretest.Env {
	// coretest already registered the file blob store "default".
	return coretest.New(t, raw.Format{})
}

// call sends a JSON request, checks its status and returns the body.
func call(
	t *testing.T,
	env *coretest.Env,
	method string,
	path string,
	body string,
	want int,
) string {
	t.Helper()
	r := env.Do(t, method, path, strings.NewReader(body), http.Header{"Content-Type": {"application/json"}})
	if r.Status != want {
		t.Fatalf("%s %s = %d %s, want %d", method, path, r.Status, r.Body, want)
	}
	return r.Body
}

func TestOnlyAdministratorsManage(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)

	env.User, env.Password = "dev", "dev-password-long"
	call(t, env, http.MethodGet, "/api/v1/repositories", "", http.StatusForbidden)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "x", "password": "xxxxxxxxxxxxxx", "admin": true}`, http.StatusForbidden)

	env.User = ""
	call(t, env, http.MethodGet, "/api/v1/repositories", "", http.StatusUnauthorized)
}

func TestBlobStoresHideTheirSecrets(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/blob-stores", `{"name": "s3", "type": "s3", "config": {"endpoint": "s3.example.org", "bucket": "b", "access_key": "id", "secret_key": "TOPSECRET"}}`, http.StatusCreated)
	body := call(t, env, http.MethodGet, "/api/v1/blob-stores", "", http.StatusOK)
	if strings.Contains(body, "TOPSECRET") || strings.Contains(body, "secret_key") {
		t.Errorf("blob store list leaks the secret key: %s", body)
	}
	if !strings.Contains(body, `"bucket":"b"`) {
		t.Errorf("blob store list lost the non-secret configuration: %s", body)
	}
	call(t, env, http.MethodPost, "/api/v1/blob-stores", `{"name": "local", "type": "file", "config": {"path": "`+t.TempDir()+`"}}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/blob-stores", `{"name": "s3", "type": "file", "config": {"path": "`+t.TempDir()+`"}}`, http.StatusConflict)
	call(t, env, http.MethodPost, "/api/v1/blob-stores", `{"name": "bad", "type": "ftp", "config": {}}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1/blob-stores", `{"name": "bad", "type": "file", "config": {}, "typo": 1}`, http.StatusBadRequest)
}

func TestRepositoryCreationIsValidated(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	// The rules themselves are tested in internal/admin; here, that a refusal answers 400.
	rejected := map[string]string{
		"bad name":       `{"name": "Bad Name", "format": "raw", "type": "hosted", "blob_store": "default"}`,
		"unknown member": `{"name": "x", "format": "raw", "type": "group", "members": ["nope"]}`,
		"negative age":   `{"name": "x", "format": "raw", "type": "hosted", "blob_store": "default", "metadata_max_age_seconds": -1}`,
	}
	for name, body := range rejected {
		if r := env.Do(t, http.MethodPost, "/api/v1/repositories", strings.NewReader(body), nil); r.Status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, r.Status, r.Body)
		}
	}
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusConflict)
}

type repositoryView struct {
	Name                  string   `json:"name"`
	Type                  string   `json:"type"`
	BlobStore             string   `json:"blob_store"`
	RemoteURL             string   `json:"remote_url"`
	MetadataMaxAgeSeconds int      `json:"metadata_max_age_seconds"`
	Members               []string `json:"members"`
	URL                   string   `json:"url"`
}

func TestGroupsAreBuiltAndReordered(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "a", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "b", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/", "metadata_max_age_seconds": 60}`, http.StatusCreated)
	body := call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["a", "b"]}`, http.StatusCreated)
	var group repositoryView
	if err := json.Unmarshal([]byte(body), &group); err != nil {
		t.Fatal(err)
	}
	if strings.Join(group.Members, ",") != "a,b" || group.URL != "/repository/all/" {
		t.Errorf("group = %+v", group)
	}

	body = call(t, env, http.MethodPut, "/api/v1/repositories/all/members", `{"members": ["b", "a"]}`, http.StatusOK)
	if err := json.Unmarshal([]byte(body), &group); err != nil {
		t.Fatal(err)
	}
	if strings.Join(group.Members, ",") != "b,a" {
		t.Errorf("members after reorder = %v", group.Members)
	}
	call(t, env, http.MethodPut, "/api/v1/repositories/a/members", `{"members": ["b"]}`, http.StatusBadRequest)

	var proxy repositoryView
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1/repositories/b", "", http.StatusOK)), &proxy); err != nil {
		t.Fatal(err)
	}
	if proxy.BlobStore != "default" || proxy.RemoteURL != "https://example.org/" || proxy.MetadataMaxAgeSeconds != 60 {
		t.Errorf("proxy = %+v", proxy)
	}
	var all []repositoryView
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1/repositories", "", http.StatusOK)), &all); err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Name != "a" || all[0].MetadataMaxAgeSeconds != 86400 {
		t.Errorf("list = %+v", all)
	}
}

func TestDeletingARepository(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "a", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["a"]}`, http.StatusCreated)
	call(t, env, http.MethodDelete, "/api/v1/repositories/a", "", http.StatusConflict)
	call(t, env, http.MethodDelete, "/api/v1/repositories/all", "", http.StatusNoContent)
	call(t, env, http.MethodDelete, "/api/v1/repositories/a", "", http.StatusNoContent)
	call(t, env, http.MethodGet, "/api/v1/repositories/a", "", http.StatusNotFound)
}

func TestPermissionsOpenAndCloseARepository(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	env.Do(t, http.MethodPut, "/repository/files/f", strings.NewReader("x"), nil)
	devGet := func() int {
		env.User, env.Password = "dev", "dev-password-long"
		defer func() {
			env.User, env.Password = "admin", coretest.AdminPassword
		}()
		return env.Do(t, http.MethodGet, "/repository/files/f", nil, nil).Status
	}

	call(t, env, http.MethodPut, "/api/v1/repositories/files/permissions/dev", `{"permission": "read"}`, http.StatusNoContent)
	if got := devGet(); got != http.StatusOK {
		t.Errorf("after grant = %d, want 200", got)
	}
	call(t, env, http.MethodDelete, "/api/v1/repositories/files/permissions/dev", "", http.StatusNoContent)
	if got := devGet(); got != http.StatusForbidden {
		t.Errorf("after revoke = %d, want 403", got)
	}
	call(t, env, http.MethodPut, "/api/v1/repositories/files/permissions/dev", `{"permission": "owner"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1/repositories/files/permissions/nobody", `{"permission": "read"}`, http.StatusNotFound)
	call(t, env, http.MethodPut, "/api/v1/repositories/nope/permissions/dev", `{"permission": "read"}`, http.StatusNotFound)
}

func TestUsers(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "short"}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "Dev!", "password": "dev-password-long"}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusConflict)
	body := call(t, env, http.MethodGet, "/api/v1/users", "", http.StatusOK)
	if body != `[{"username":"admin","admin":true},{"username":"dev","admin":false}]`+"\n" {
		t.Errorf("users = %s", body)
	}
}

func TestAUserIssuesTheirOwnTokens(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1/repositories/files/permissions/dev", `{"permission": "write"}`, http.StatusNoContent)

	env.User, env.Password = "dev", "dev-password-long"
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodPost, "/api/v1/me/tokens", `{"name": "ci"}`, http.StatusCreated)), &issued); err != nil {
		t.Fatal(err)
	}
	call(t, env, http.MethodPost, "/api/v1/me/tokens", `{"name": "ci"}`, http.StatusConflict)
	past := time.Now().Add(-time.Hour).Format(time.RFC3339)
	call(t, env, http.MethodPost, "/api/v1/me/tokens", `{"name": "old", "expires_at": "`+past+`"}`, http.StatusBadRequest)

	env.User = ""
	call(t, env, http.MethodPost, "/api/v1/me/tokens", `{"name": "anon"}`, http.StatusUnauthorized)
	r := env.Do(t, http.MethodPut, "/repository/files/built.txt", strings.NewReader("x"), http.Header{"Authorization": {"Bearer " + issued.Token}})
	if r.Status != http.StatusCreated {
		t.Errorf("upload with the issued token = %d, want 201", r.Status)
	}
}
