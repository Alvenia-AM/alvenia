// SPDX-License-Identifier: EUPL-1.2

package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/alvenia-am/alvenia/internal/api"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
)

// contract routes requests through the API contract, its paths relative to /api/v1beta.
var contract = sync.OnceValues(func() (routers.Router, error) {
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, err
	}
	spec.Servers = nil
	return gorillamux.NewRouter(spec)
})

// conforms fails the test when the answer to method path is not one the contract describes.
func conforms(
	t *testing.T,
	method string,
	path string,
	r coretest.Response,
) {
	t.Helper()
	router, err := contract()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, strings.TrimPrefix(path, "/api/v1beta"), nil)
	route, params, err := router.FindRoute(req)
	if err != nil {
		t.Fatalf("%s %s is not in the contract: %v", method, path, err)
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 r.Status,
		Header:                 r.Header,
		Body:                   io.NopCloser(strings.NewReader(r.Body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(t.Context(), in); err != nil {
		t.Errorf("%s %s answered %d %s, which breaks the contract: %v", method, path, r.Status, r.Body, err)
	}
}

func newEnv(
	t *testing.T,
) *coretest.Env {
	// coretest already registered the file blob store "default".
	return coretest.New(t, raw.Format{})
}

// call sends a JSON request, checks its status and that the answer keeps to the contract, and returns the body.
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
	conforms(t, method, path, r)
	return r.Body
}

// join makes the user a member of the default organization, as its administrator does before granting anything.
func join(
	t *testing.T,
	env *coretest.Env,
	username string,
) {
	t.Helper()
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/members/"+username, `{"role": "member"}`, http.StatusNoContent)
}

func TestOnlyAdministratorsManage(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	join(t, env, "dev")

	// A member who does not administer the organization is told it does not exist, as a stranger is.
	env.User, env.Password = "dev", "dev-password-long"
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories", "", http.StatusNotFound)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "x", "password": "xxxxxxxxxxxxxx", "admin": true}`, http.StatusForbidden)

	env.User = ""
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories", "", http.StatusUnauthorized)
}

func TestThePlatformAdministratorSeesNoOrganizationTheyAreNotIn(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "acme", "name": "Acme"}`, http.StatusCreated)
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations", "", http.StatusOK); !strings.Contains(got, `"slug":"acme"`) {
		t.Errorf("the platform administrator lists %s, without acme", got)
	}
	call(t, env, http.MethodGet, "/api/v1beta/organizations/acme/repositories", "", http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/acme/blob-stores", "", http.StatusNotFound)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/acme/blob-stores", `{"name": "default", "type": "file", "config": {"path": "default"}}`, http.StatusNotFound)

	// The platform names the organization's administrator, who then manages it alone, its storage included.
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "ann", "password": "ann-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/acme/members/ann", `{"role": "admin"}`, http.StatusNoContent)
	env.User, env.Password = "ann", "ann-password-long"
	call(t, env, http.MethodPost, "/api/v1beta/organizations/acme/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusBadRequest)
	if got := call(t, env, http.MethodPost, "/api/v1beta/organizations/acme/blob-stores", `{"name": "default", "type": "file", "config": {"path": "default"}}`, http.StatusCreated); !strings.Contains(got, `"organization":"acme"`) {
		t.Errorf("acme's blob store = %s, want it owned by acme", got)
	}
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/default", "", http.StatusNotFound)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/acme/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories", "", http.StatusNotFound)
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/acme/repositories/files", "", http.StatusOK); !strings.Contains(got, `"url":"/repository/acme/files/"`) {
		t.Errorf("acme/files = %s", got)
	}
	// The same name lives in two organizations.
	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/acme/repositories/files", "", http.StatusNotFound)
}

func TestAnOrganizationIsReadAndItsMembersManagedByItsAdministrator(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "treasury", "name": "Treasury", "parent": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "ann", "password": "ann-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "bob", "password": "bob-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/treasury/members/ann", `{"role": "admin"}`, http.StatusNoContent)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/treasury/members/bob", `{"role": "member"}`, http.StatusNoContent)

	env.User, env.Password = "ann", "ann-password-long"
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury", "", http.StatusOK); got != `{"name":"Treasury","parent":"default","slug":"treasury"}`+"\n" {
		t.Errorf("treasury = %s", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations", "", http.StatusOK); !strings.Contains(got, `"slug":"treasury"`) {
		t.Errorf("ann's organizations = %s, without the one she administers", got)
	}
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/members", "", http.StatusOK); got != `[{"role":"admin","username":"ann"},{"role":"member","username":"bob"}]`+"\n" {
		t.Errorf("treasury's members = %s", got)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/treasury/members/bob", "", http.StatusNoContent)
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/members", "", http.StatusOK); strings.Contains(got, "bob") {
		t.Errorf("treasury's members after removing bob = %s", got)
	}

	// A member who administers nothing there is told the organization does not exist.
	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodPut, "/api/v1beta/organizations/treasury/members/bob", `{"role": "member"}`, http.StatusNoContent)
	env.User, env.Password = "bob", "bob-password-long"
	call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury", "", http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/members", "", http.StatusNotFound)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/treasury/members/ann", "", http.StatusNotFound)
}

func TestDeletingAnOrganizationTellsNothingToWhoCannotSeeIt(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "acme", "name": "Acme"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "ann", "password": "ann-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "bob", "password": "bob-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/acme/members/ann", `{"role": "admin"}`, http.StatusNoContent)

	// To a stranger, a root organization that exists and one that does not answer alike.
	env.User, env.Password = "bob", "bob-password-long"
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/acme", "", http.StatusNotFound)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/nope", "", http.StatusNotFound)
	// Its own administrator sees it, and may not delete it, a root as a sub-organization.
	env.User, env.Password = "ann", "ann-password-long"
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/acme", "", http.StatusForbidden)
	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "treasury", "name": "Treasury", "parent": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/treasury/members/bob", `{"role": "admin"}`, http.StatusNoContent)
	env.User, env.Password = "bob", "bob-password-long"
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/treasury", "", http.StatusForbidden)
	env.User, env.Password = "ann", "ann-password-long"
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/treasury", "", http.StatusNotFound)
	// An administrator of the parent deletes it.
	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/treasury", "", http.StatusNoContent)
}

func TestATokenNeverCarriesThePlatformAdministratorsRight(t *testing.T) {
	env := newEnv(t)
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "ci", "organization": "default"}`, http.StatusCreated)), &issued); err != nil {
		t.Fatal(err)
	}
	env.Password = issued.Token
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "acme", "name": "Acme"}`, http.StatusForbidden)
	call(t, env, http.MethodGet, "/api/v1beta/users", "", http.StatusForbidden)
}

func TestASubOrganizationUsesTheBlobStoresAboveWithoutReadingThem(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations", `{"slug": "treasury", "name": "Treasury", "parent": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "ann", "password": "ann-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/treasury/members/ann", `{"role": "admin"}`, http.StatusNoContent)
	sharing := "/api/v1beta/organizations/default/blob-stores/default/sharing"
	if got := call(t, env, http.MethodGet, sharing, "", http.StatusOK); got != `{"organizations":[],"sharing":"none","still_used_by":[]}`+"\n" {
		t.Errorf("a new blob store's sharing = %s, want none", got)
	}
	call(t, env, http.MethodPut, sharing, `{"sharing": "selected", "organizations": ["nope"]}`, http.StatusBadRequest)

	// Not shared, default's blob store does not exist for the treasury.
	env.User, env.Password = "ann", "ann-password-long"
	if list := call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/blob-stores", "", http.StatusOK); list != "[]\n" {
		t.Errorf("the treasury's blob stores before the share = %s, want none", list)
	}
	call(t, env, http.MethodPost, "/api/v1beta/organizations/treasury/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, sharing, `{"sharing": "all"}`, http.StatusNotFound)

	env.User, env.Password = "admin", coretest.AdminPassword
	call(t, env, http.MethodPut, sharing, `{"sharing": "selected", "organizations": ["treasury"]}`, http.StatusOK)
	env.User, env.Password = "ann", "ann-password-long"
	list := call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/blob-stores", "", http.StatusOK)
	if list != `[{"name":"default","organization":"default","type":"file"}]`+"\n" {
		t.Errorf("the treasury's blob stores = %s, want default's by name and owner only", list)
	}
	call(t, env, http.MethodGet, "/api/v1beta/organizations/treasury/blob-stores/default", "", http.StatusNotFound)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/default", "", http.StatusNotFound)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/treasury/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)

	// Withdrawn, the share is accepted, and the answer names the repository left in the store.
	env.User, env.Password = "admin", coretest.AdminPassword
	if got := call(t, env, http.MethodPut, sharing, `{"sharing": "none"}`, http.StatusOK); got != `{"organizations":[],"sharing":"none","still_used_by":["treasury/files"]}`+"\n" {
		t.Errorf("withdrawing the share = %s, want treasury/files still using it", got)
	}
}

func TestBlobStoresHideTheirSecrets(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "s3", "type": "s3", "config": {"endpoint": "s3.example.org", "bucket": "b", "access_key": "id", "secret_key": "TOPSECRET"}}`, http.StatusCreated)
	for _, path := range []string{"/api/v1beta/organizations/default/blob-stores", "/api/v1beta/organizations/default/blob-stores/s3"} {
		if body := call(t, env, http.MethodGet, path, "", http.StatusOK); strings.Contains(body, "TOPSECRET") || strings.Contains(body, "secret_key") {
			t.Errorf("%s leaks the secret key: %s", path, body)
		}
	}
	if body := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/blob-stores/s3", "", http.StatusOK); !strings.Contains(body, `"bucket":"b"`) {
		t.Errorf("the blob store lost its non-secret configuration: %s", body)
	}
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "local", "type": "file", "config": {"path": "local"}}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "s3", "type": "file", "config": {"path": "other"}}`, http.StatusConflict)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "ftp", "config": {}}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "file", "config": {}, "typo": 1}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "file"}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "s3", "config": {"endpoint": "s3.example.org"}}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "file", "config": {"path": "/tmp/x", "bucket": "b"}}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/blob-stores", `{"name": "bad", "type": "file", "config": null}`, http.StatusBadRequest)
}

func TestRepositoryCreationIsValidated(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	// The rules themselves are tested in internal/admin; here, that a refusal answers 400.
	rejected := map[string]string{
		"bad name":       `{"name": "Bad Name", "format": "raw", "type": "hosted", "blob_store": "default"}`,
		"unknown member": `{"name": "x", "format": "raw", "type": "group", "members": ["nope"]}`,
		"negative age":   `{"name": "x", "format": "raw", "type": "hosted", "blob_store": "default", "metadata_max_age_seconds": -1}`,
		"ftp remote":     `{"name": "x", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "ftp://example.org/"}`,
		// What each type requires, and what it does not take.
		"hosted without store":   `{"name": "x", "format": "raw", "type": "hosted"}`,
		"proxy without remote":   `{"name": "x", "format": "raw", "type": "proxy", "blob_store": "default"}`,
		"group without members":  `{"name": "x", "format": "raw", "type": "group"}`,
		"hosted with remote":     `{"name": "x", "format": "raw", "type": "hosted", "blob_store": "default", "remote_url": "https://example.org/"}`,
		"hosted with max age":    `{"name": "x", "format": "raw", "type": "hosted", "blob_store": "default", "metadata_max_age_seconds": 60}`,
		"group with store":       `{"name": "x", "format": "raw", "type": "group", "members": [], "blob_store": "default"}`,
		"unknown type":           `{"name": "x", "format": "raw", "type": "mirror", "blob_store": "default"}`,
		"max age over a year":    `{"name": "x", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/", "metadata_max_age_seconds": 31536001}`,
		"cleanup over a century": `{"name": "x", "format": "raw", "type": "hosted", "blob_store": "default", "cleanup_unused_days": 36501}`,
	}
	for name, body := range rejected {
		if r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories", strings.NewReader(body), nil); r.Status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, r.Status, r.Body)
		}
	}
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusConflict)
}

type repositoryView struct {
	Name                  string   `json:"name"`
	Type                  string   `json:"type"`
	BlobStore             string   `json:"blob_store"`
	RemoteURL             string   `json:"remote_url"`
	MetadataMaxAgeSeconds int      `json:"metadata_max_age_seconds"`
	AnonymousRead         bool     `json:"anonymous_read"`
	CleanupUnusedDays     int      `json:"cleanup_unused_days"`
	MaxUploadBytes        int64    `json:"max_upload_bytes"`
	UploadLimitBytes      int64    `json:"upload_limit_bytes"`
	Members               []string `json:"members"`
	URL                   string   `json:"url"`
}

func TestGroupsAreBuiltAndReordered(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "a", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "b", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/", "metadata_max_age_seconds": 60}`, http.StatusCreated)
	body := call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["a", "b"]}`, http.StatusCreated)
	var group repositoryView
	if err := json.Unmarshal([]byte(body), &group); err != nil {
		t.Fatal(err)
	}
	if strings.Join(group.Members, ",") != "a,b" || group.URL != "/repository/default/all/" {
		t.Errorf("group = %+v", group)
	}

	body = call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/all/members", `{"members": ["b", "a"]}`, http.StatusOK)
	if err := json.Unmarshal([]byte(body), &group); err != nil {
		t.Fatal(err)
	}
	if strings.Join(group.Members, ",") != "b,a" {
		t.Errorf("members after reorder = %v", group.Members)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/a/members", `{"members": ["b"]}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/all/members", `{"members": ["a", "a"]}`, http.StatusBadRequest)

	var proxy repositoryView
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/b", "", http.StatusOK)), &proxy); err != nil {
		t.Fatal(err)
	}
	if proxy.BlobStore != "default" || proxy.RemoteURL != "https://example.org/" || proxy.MetadataMaxAgeSeconds != 60 {
		t.Errorf("proxy = %+v", proxy)
	}
	var all []repositoryView
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories", "", http.StatusOK)), &all); err != nil {
		t.Fatal(err)
	}
	// Listed by name; only the proxy "b" has an index max age.
	if len(all) != 3 || all[0].Name != "a" || all[0].MetadataMaxAgeSeconds != 0 || all[2].Name != "b" || all[2].MetadataMaxAgeSeconds != 60 {
		t.Errorf("list = %+v", all)
	}
}

func TestDeletingARepository(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "a", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "all", "format": "raw", "type": "group", "members": ["a"]}`, http.StatusCreated)
	// A member leaves its groups with it.
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/a", "", http.StatusNoContent)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/a", "", http.StatusNotFound)
	if got := call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/all", "", http.StatusOK); !strings.Contains(got, `"members":[]`) {
		t.Errorf("group after deleting its member = %s, want no member", got)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/all", "", http.StatusNoContent)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/all", "", http.StatusNotFound)
}

func TestPermissionsOpenAndCloseARepository(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	join(t, env, "dev")
	env.Do(t, http.MethodPut, "/repository/default/files/f", strings.NewReader("x"), nil)
	devGet := func() int {
		env.User, env.Password = "dev", "dev-password-long"
		defer func() {
			env.User, env.Password = "admin", coretest.AdminPassword
		}()
		return env.Do(t, http.MethodGet, "/repository/default/files/f", nil, nil).Status
	}

	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "read"}`, http.StatusNoContent)
	if got := devGet(); got != http.StatusOK {
		t.Errorf("after grant = %d, want 200", got)
	}
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/files/permissions/dev", "", http.StatusNoContent)
	if got := devGet(); got != http.StatusForbidden {
		t.Errorf("after revoke = %d, want 403", got)
	}
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "owner"}`, http.StatusBadRequest)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/nobody", `{"permission": "read"}`, http.StatusNotFound)
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/nope/permissions/dev", `{"permission": "read"}`, http.StatusNotFound)
}

func TestUsers(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "short"}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "Dev!", "password": "dev-password-long"}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusConflict)
	var users []api.User
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1beta/users", "", http.StatusOK)), &users); err != nil {
		t.Fatal(err)
	}
	want := []api.User{{Username: "admin", Admin: true}, {Username: "dev", Admin: false}}
	// The contract keeps the field "admin", which now means administering the platform.
	if len(users) != len(want) || users[0] != want[0] || users[1] != want[1] {
		t.Errorf("users = %+v, want %+v", users, want)
	}
}

func TestErrorsAreProblemDetails(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	cases := []struct {
		name   string
		user   string
		method string
		path   string
		body   string
		status int
		detail bool
	}{
		{"invalid", "admin", http.MethodPost, "/api/v1beta/users", `{"username": "dev"}`, http.StatusBadRequest, true},
		{"unknown field", "admin", http.MethodPost, "/api/v1beta/users", `{"username": "x", "password": "xxxxxxxxxxxxxx", "typo": 1}`, http.StatusBadRequest, true},
		{"unauthenticated", "", http.MethodGet, "/api/v1beta/users", "", http.StatusUnauthorized, false},
		{"forbidden", "dev", http.MethodGet, "/api/v1beta/users", "", http.StatusForbidden, false},
		{"not found", "admin", http.MethodGet, "/api/v1beta/organizations/default/repositories/nope", "", http.StatusNotFound, true},
		{"conflict", "admin", http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusConflict, true},
		{"unknown route", "admin", http.MethodGet, "/api/v1beta/nowhere", "", http.StatusNotFound, true},
	}
	passwords := map[string]string{"admin": coretest.AdminPassword, "dev": "dev-password-long"}
	for _, c := range cases {
		env.User, env.Password = c.user, passwords[c.user]
		r := env.Do(t, c.method, c.path, strings.NewReader(c.body), http.Header{"Content-Type": {"application/json"}})
		var p api.Problem
		if err := json.Unmarshal([]byte(r.Body), &p); err != nil {
			t.Fatalf("%s: body %q is not a problem: %v", c.name, r.Body, err)
		}
		if r.Status != c.status || p.Status != c.status || p.Title != http.StatusText(c.status) || p.Type != "about:blank" {
			t.Errorf("%s = %d %+v, want a %d problem", c.name, r.Status, p, c.status)
		}
		if got := r.Header.Get("Content-Type"); got != "application/problem+json" {
			t.Errorf("%s content type = %q", c.name, got)
		}
		if (p.Detail != nil) != c.detail {
			t.Errorf("%s detail = %v, want one: %v", c.name, p.Detail, c.detail)
		}
	}
}

func TestAnInvalidNameInThePathIsRefused(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodGet, "/api/v1beta/organizations/default/repositories/Bad!", "", http.StatusBadRequest)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/Bad!", "", http.StatusBadRequest)
	call(t, env, http.MethodDelete, "/api/v1beta/organizations/default/repositories/files/permissions/Bad!", "", http.StatusBadRequest)
}

func TestAWrongMethodListsTheAllowedOnes(t *testing.T) {
	env := newEnv(t)
	for path, want := range map[string]string{"/api/v1beta/users": "GET, POST", "/api/v1beta/organizations/default/repositories/files": "GET, PUT, DELETE"} {
		r := env.Do(t, http.MethodPatch, path, nil, nil)
		if r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") != want {
			t.Errorf("PATCH %s = %d, Allow %q, want 405 with %q", path, r.Status, r.Header.Get("Allow"), want)
		}
	}
}

func TestATooLargeBodyIsRefused(t *testing.T) {
	env := newEnv(t)
	body := `{"username": "dev", "password": "` + strings.Repeat("x", 1<<20) + `"}`
	call(t, env, http.MethodPost, "/api/v1beta/users", body, http.StatusRequestEntityTooLarge)
}

func TestTheContractIsServedToAnyone(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	var doc struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, "/api/v1beta/openapi.json", "", http.StatusOK)), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Paths["/organizations/{org}/repositories/{name}"] == nil {
		t.Errorf("served contract = %s with %d paths, want 3.1.0 and the repositories of an organization", doc.OpenAPI, len(doc.Paths))
	}
	// Credentials are checked before the operation, so wrong ones are refused even here.
	env.User, env.Password = "admin", "wrong-password"
	call(t, env, http.MethodGet, "/api/v1beta/openapi.json", "", http.StatusUnauthorized)
}

func TestTheDocumentationRendersTheServedContract(t *testing.T) {
	env := newEnv(t)
	env.User = ""
	page := env.Do(t, http.MethodGet, "/api/v1beta/docs", nil, nil)
	if page.Status != http.StatusOK || !strings.Contains(page.Body, `spec-url="openapi.json"`) {
		t.Fatalf("docs page = %d %s", page.Status, page.Body)
	}
	// What the page's relative references resolve to.
	for _, ref := range []string{"/api/v1beta/openapi.json", "/api/v1beta/docs/redoc.standalone.js"} {
		if r := env.Do(t, http.MethodGet, ref, nil, nil); r.Status != http.StatusOK {
			t.Errorf("GET %s = %d", ref, r.Status)
		}
	}
	if csp := page.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "worker-src blob:") {
		t.Errorf("docs policy = %q", csp)
	}
}

func TestAUserIssuesTheirOwnTokens(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/organizations/default/repositories", `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "dev", "password": "dev-password-long"}`, http.StatusCreated)
	join(t, env, "dev")
	call(t, env, http.MethodPut, "/api/v1beta/organizations/default/repositories/files/permissions/dev", `{"permission": "write"}`, http.StatusNoContent)

	env.User, env.Password = "dev", "dev-password-long"
	var issued struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "ci", "organization": "default"}`, http.StatusCreated)), &issued); err != nil {
		t.Fatal(err)
	}
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "ci", "organization": "default"}`, http.StatusConflict)
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "elsewhere", "organization": "acme"}`, http.StatusBadRequest)
	shown := env.Do(t, http.MethodPost, "/api/v1beta/me/tokens", strings.NewReader(`{"name": "cd", "organization": "default"}`), http.Header{"Content-Type": {"application/json"}})
	if shown.Status != http.StatusCreated || shown.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("issued token = %d, Cache-Control %q, want 201 not stored", shown.Status, shown.Header.Get("Cache-Control"))
	}
	past := time.Now().Add(-time.Hour).Format(time.RFC3339)
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "old", "organization": "default", "expires_at": "`+past+`"}`, http.StatusBadRequest)

	env.User = ""
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "anon", "organization": "default"}`, http.StatusUnauthorized)
	r := env.Do(t, http.MethodPut, "/repository/default/files/built.txt", strings.NewReader("x"), http.Header{"Authorization": {"Bearer " + issued.Token}})
	if r.Status != http.StatusCreated {
		t.Errorf("upload with the issued token = %d, want 201", r.Status)
	}

	// A token never issues another, sent as a password or as a bearer.
	env.User, env.Password = "dev", issued.Token
	call(t, env, http.MethodPost, "/api/v1beta/me/tokens", `{"name": "forever", "organization": "default"}`, http.StatusForbidden)
	env.User = ""
	bearer := env.Do(t, http.MethodPost, "/api/v1beta/me/tokens", strings.NewReader(`{"name": "forever", "organization": "default"}`), http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + issued.Token}})
	if bearer.Status != http.StatusForbidden {
		t.Errorf("token issued with a bearer token = %d, want 403", bearer.Status)
	}
}

func TestAnAccountIsDisabledThroughTheAPIAndKeptWhenLeftOut(t *testing.T) {
	env := newEnv(t)
	call(t, env, http.MethodPost, "/api/v1beta/users", `{"username": "ops", "password": "ops-password-long"}`, http.StatusCreated)
	if body := call(t, env, http.MethodPut, "/api/v1beta/users/ops", `{"admin": false, "disabled": true}`, http.StatusOK); !strings.Contains(body, `"disabled":true`) {
		t.Errorf("disabled account = %s", body)
	}
	if body := call(t, env, http.MethodPut, "/api/v1beta/users/ops", `{"admin": false}`, http.StatusOK); !strings.Contains(body, `"disabled":true`) {
		t.Errorf("account updated without its state = %s, want it kept disabled", body)
	}
	call(t, env, http.MethodPut, "/api/v1beta/users/admin", `{"admin": true, "disabled": true}`, http.StatusBadRequest)
	env.User, env.Password = "ops", "ops-password-long"
	call(t, env, http.MethodGet, "/api/v1beta/organizations", "", http.StatusUnauthorized)
}
