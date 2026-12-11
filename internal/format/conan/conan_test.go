// SPDX-License-Identifier: EUPL-1.2

package conan

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	ref     = "v2/conans/hello/1.0/_/_/"
	rrev    = "r1"
	pkgID   = "da39a3ee5e6b4b0d3255bfef95601890afd80709"
	recipe  = ref + "revisions/" + rrev + "/"
	binary  = recipe + "packages/" + pkgID + "/"
	address = "/repository/default/cpp/"
)

func TestPathsAreReadByTheirShape(t *testing.T) {
	for p, want := range map[string]kind{
		ref + "latest":                              latest,
		ref + "revisions":                           revisions,
		recipe + "files":                            files,
		recipe + "files/conanfile.py":               file,
		recipe + "search":                           search,
		binary + "latest":                           latest,
		binary + "revisions":                        revisions,
		binary + "revisions/p1/files":               files,
		binary + "revisions/p1/files/conaninfo.txt": file,
		"v2/conans/hello/1.0/_/latest":              invalid,
		"v2/conans/he!lo/1.0/_/_/latest":            invalid,
		ref + "other":                               invalid,
		recipe + "files/a/b":                        invalid,
		binary + "search":                           invalid,
		binary + "revisions/p1/packages/x/latest":   invalid,
		recipe + "packages/" + pkgID:                invalid,
		"v1/conans/x":                               invalid,
	} {
		if got := parse(p); got != want {
			t.Errorf("parse(%s) = %d, want %d", p, got, want)
		}
	}
	f := Format{}
	if !f.Mutable(ref+"latest") || !f.Mutable(recipe+"files") || f.Mutable(recipe+"files/conanfile.py") || f.Name() != "conan" {
		t.Error("the lists must be revalidated, a revision's file never")
	}
}

func put(
	t *testing.T,
	env *coretest.Env,
	p string,
	body string,
) {
	t.Helper()
	if r := env.Do(t, http.MethodPut, address+p, strings.NewReader(body), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT %s = %d %s", p, r.Status, r.Body)
	}
}

func getJSON(
	t *testing.T,
	env *coretest.Env,
	p string,
	v any,
) int {
	t.Helper()
	r := env.Do(t, http.MethodGet, p, nil, nil)
	if r.Status == http.StatusOK {
		if err := json.Unmarshal([]byte(r.Body), v); err != nil {
			t.Fatalf("GET %s: %q: %v", p, r.Body, err)
		}
	}
	return r.Status
}

func TestUploadedRevisionsAreListedNewestFirst(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "cpp", Format: "conan", Type: meta.Hosted})
	put(t, env, recipe+"files/conanfile.py", "recipe")
	put(t, env, recipe+"files/conanmanifest.txt", "manifest")
	put(t, env, binary+"revisions/p1/files/conaninfo.txt", "info")
	// Revision times are stored to the microsecond and written to the millisecond.
	time.Sleep(5 * time.Millisecond)
	put(t, env, ref+"revisions/r2/files/conanfile.py", "recipe 2")
	// conan upload --force sends a revision's files again: the same is accepted, other content refused.
	put(t, env, recipe+"files/conanfile.py", "recipe")
	if r := env.Do(t, http.MethodPut, address+recipe+"files/conanfile.py", strings.NewReader("other"), nil); r.Status != http.StatusConflict {
		t.Errorf("other content for a revision's file = %d %s, want 409", r.Status, r.Body)
	}
	var last revision
	if getJSON(t, env, address+ref+"latest", &last); last.Revision != "r2" || !strings.HasSuffix(last.Time, "+0000") || len(last.Time) != len(timeLayout) {
		t.Errorf("latest = %+v, want r2 with its time", last)
	}
	var list struct {
		Revisions []revision `json:"revisions"`
	}
	if getJSON(t, env, address+ref+"revisions", &list); len(list.Revisions) != 2 || list.Revisions[0].Revision != "r2" || list.Revisions[1].Revision != rrev {
		t.Errorf("revisions = %+v, want r2 then r1", list.Revisions)
	}
	var listed struct {
		Files map[string]json.RawMessage `json:"files"`
	}
	if getJSON(t, env, address+recipe+"files", &listed); len(listed.Files) != 2 || listed.Files["conanfile.py"] == nil {
		t.Errorf("files = %v", listed.Files)
	}
	var pkg revision
	if getJSON(t, env, address+binary+"latest", &pkg); pkg.Revision != "p1" {
		t.Errorf("package latest = %+v", pkg)
	}
	var found map[string]json.RawMessage
	if getJSON(t, env, address+recipe+"search", &found); len(found) != 1 || found[pkgID] == nil {
		t.Errorf("search = %v, want the one package", found)
	}
	if r := env.Do(t, http.MethodGet, address+recipe+"files/conanfile.py", nil, nil); r.Body != "recipe" {
		t.Errorf("conanfile.py = %d %q", r.Status, r.Body)
	}
	for _, p := range []string{"v2/conans/other/1.0/_/_/latest", ref + "revisions/r9/files", ref + "nonsense"} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.Status)
		}
	}
	if r := env.Do(t, http.MethodHead, address+ref+"latest", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD latest = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPut, address+ref+"latest", strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT to a list = %d, want 405", r.Status)
	}
}

func TestTheServerSaysItServesRevisionsAndHandsTheTokenBack(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "cpp", Format: "conan", Type: meta.Hosted})
	if r := env.Do(t, http.MethodGet, address+"v1/ping", nil, nil); r.Status != http.StatusOK || r.Header.Get("X-Conan-Server-Capabilities") != "revisions" {
		t.Errorf("ping = %d %v", r.Status, r.Header)
	}
	if r := env.Do(t, http.MethodGet, address+"v2/users/authenticate", nil, nil); r.Status != http.StatusUnauthorized || !strings.Contains(r.Body, "token as the password") {
		t.Errorf("authenticate with a password = %d %s, want 401 asking for a token", r.Status, r.Body)
	}
	token, err := env.Auth.CreateToken(t.Context(), userID(t, env), env.Org.ID, "conan", nil)
	if err != nil {
		t.Fatal(err)
	}
	env.Password = token
	r := env.Do(t, http.MethodGet, address+"v2/users/authenticate", nil, nil)
	if r.Status != http.StatusOK || r.Body != token {
		t.Errorf("authenticate with a token = %d, want the token back", r.Status)
	}
	if r.Header.Get("Content-Type") != "text/plain" || r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("the token comes back with %v, want plain text, nosniff and no-store", r.Header)
	}
	if r := env.Do(t, http.MethodGet, address+"v2/users/check_credentials", nil, nil); r.Status != http.StatusOK {
		t.Errorf("check_credentials = %d, want 200", r.Status)
	}
	// A token that is none is refused before either route answers, as on any route of the repository.
	env.Password = "alv_forged"
	for _, p := range []string{"v2/users/check_credentials", "v2/users/authenticate"} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != http.StatusUnauthorized {
			t.Errorf("%s with a forged token = %d, want 401", p, r.Status)
		}
	}
	env.Password = token
	env.User = ""
	public := env.Repository(t, meta.Repository{Name: "public", Format: "conan", Type: meta.Hosted, AnonymousRead: true})
	if r := env.Do(t, http.MethodGet, "/repository/default/"+public.Name+"/v2/users/check_credentials", nil, nil); r.Status != http.StatusUnauthorized {
		t.Errorf("check_credentials with none = %d, want 401", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/"+public.Name+"/v2/users/authenticate", nil, nil); r.Status != http.StatusUnauthorized {
		t.Errorf("authenticate with no credentials = %d, want 401", r.Status)
	}
}

func userID(
	t *testing.T,
	env *coretest.Env,
) int64 {
	t.Helper()
	var id int64
	if err := env.Pool.QueryRow(t.Context(), `SELECT user_id FROM memberships LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// conanCenter serves the lists of zlib/1.3.1 as ConanCenter does.
func conanCenter(
	t *testing.T,
	search string,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "v2/conans/zlib/1.3.1/_/_/latest":
			_, _ = w.Write([]byte(`{"revision":"z1","time":"2025-12-09T12:51:39.337+0000"}`))
		case "v2/conans/zlib/1.3.1/_/_/revisions":
			_, _ = w.Write([]byte(`{"reference":"zlib/1.3.1@_/_","revisions":[{"revision":"z1","time":"2025-12-09T12:51:39.337+0000"}]}`))
		case "v2/conans/zlib/1.3.1/_/_/revisions/z1/files":
			_, _ = w.Write([]byte(`{"files":{"conanfile.py":{},"conanmanifest.txt":{}}}`))
		case "v2/conans/zlib/1.3.1/_/_/revisions/z1/search":
			_, _ = w.Write([]byte(search))
		case "v2/conans/zlib/1.3.1/_/_/revisions/z1/files/conanfile.py":
			_, _ = w.Write([]byte("remote recipe"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyPassesItsRemoteListsOnAndAGroupAnswersFromItsMembers(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "cpp", Format: "conan", Type: meta.Hosted})
	put(t, env, "v2/conans/zlib/1.3.1/_/_/revisions/ours/files/conanfile.py", "our recipe")
	proxy := env.Repository(t, meta.Repository{Name: "center", Format: "conan", Type: meta.Proxy, RemoteURL: conanCenter(t, `{"`+pkgID+`":{"settings":{"os":"Linux"}}}`).URL, MetadataMaxAge: 3600e9})
	group := env.Group(t, "cpp-all", "conan", hosted, proxy)
	at := "/repository/default/" + group.Name + "/v2/conans/zlib/1.3.1/_/_/"
	var list struct {
		Revisions []revision `json:"revisions"`
	}
	if getJSON(t, env, at+"revisions", &list); len(list.Revisions) != 2 || list.Revisions[0].Revision != "ours" || list.Revisions[1].Revision != "z1" {
		t.Errorf("merged revisions = %+v, want ours then the remote's", list.Revisions)
	}
	var last revision
	if getJSON(t, env, "/repository/default/center/v2/conans/zlib/1.3.1/_/_/latest", &last); last.Revision != "z1" {
		t.Errorf("proxy latest = %+v", last)
	}
	var listed struct {
		Files map[string]json.RawMessage `json:"files"`
	}
	if getJSON(t, env, at+"revisions/z1/files", &listed); len(listed.Files) != 2 {
		t.Errorf("remote files through the group = %v", listed.Files)
	}
	var found map[string]map[string]any
	if getJSON(t, env, at+"revisions/z1/search", &found); found[pkgID]["settings"] == nil {
		t.Errorf("remote search through the group = %v, want the remote's package info", found)
	}
	if r := env.Do(t, http.MethodGet, at+"revisions/z1/files/conanfile.py", nil, nil); r.Body != "remote recipe" {
		t.Errorf("remote file through the group = %d %q", r.Status, r.Body)
	}
}

func TestARemoteListOfNothingIsNoAnswer(t *testing.T) {
	env := coretest.New(t, Format{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`{"files":{}}`))
		case strings.HasSuffix(r.URL.Path, "/search"):
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{"revisions":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	proxy := env.Repository(t, meta.Repository{Name: "empty", Format: "conan", Type: meta.Proxy, RemoteURL: srv.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "empty-all", "conan", proxy)
	for _, p := range []string{"latest", "revisions", "revisions/z1/files", "revisions/z1/search"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/empty-all/v2/conans/zlib/1.3.1/_/_/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("%s from a remote listing nothing = %d, want 404", p, r.Status)
		}
	}
}

func TestAGroupRefusesARemoteListItCannotRead(t *testing.T) {
	env := coretest.New(t, Format{})
	for name, search := range map[string]string{"broken": `{`, "huge": `{"x":"` + strings.Repeat("x", maxRemoteList) + `"}`} {
		proxy := env.Repository(t, meta.Repository{Name: name, Format: "conan", Type: meta.Proxy, RemoteURL: conanCenter(t, search).URL, MetadataMaxAge: 3600e9})
		env.Group(t, name+"-all", "conan", proxy)
		if r := env.Do(t, http.MethodGet, "/repository/default/"+name+"-all/v2/conans/zlib/1.3.1/_/_/revisions/z1/search", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("%s remote search = %d, want 502", name, r.Status)
		}
	}
}
