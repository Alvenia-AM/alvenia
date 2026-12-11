// SPDX-License-Identifier: EUPL-1.2

package gomod

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestParseVersionFileUnescapesTheModuleAndVersion(t *testing.T) {
	f, ok := parseVersionFile("github.com/!azure/sdk/@v/v1.2.3-!r!c1.info")
	if !ok || f.module != "github.com/Azure/sdk" || f.version != "v1.2.3-RC1" || f.ext != "info" {
		t.Fatalf("parseVersionFile = %+v, %v; want github.com/Azure/sdk v1.2.3-RC1 info", f, ok)
	}
	for _, p := range []string{
		"example.com/lib/v1.0.0.info",
		"example.com/lib/@v/v1.0.0.txt",
		"example.com/lib/@v/v1",
		"example.com/Lib/@v/v1.0.0.info",
		"example.com/lib/@v/v1.0.info",
		"example.com/lib/@v/v2.0.0.info",
		"-bad/@v/v1.0.0.info",
		"example.com/lib/@v/v1.0.0-!.info",
	} {
		if f, ok := parseVersionFile(p); ok {
			t.Errorf("%s parsed as %+v", p, f)
		}
	}
}

func TestOnlyTheListAndLatestAreMutable(t *testing.T) {
	f := Format{}
	if !f.Mutable("example.com/lib/@v/list") || !f.Mutable("example.com/lib/@latest") || f.Mutable("example.com/lib/@v/v1.0.0.zip") {
		t.Error("the list and @latest must be revalidated, a version's files never")
	}
}

func put(
	t *testing.T,
	env *coretest.Env,
	path string,
	body string,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPut, "/repository/default/go/"+path, strings.NewReader(body), nil)
}

// moduleZip is a module zip of module at version as go mod download expects it: its files under module@version/.
func moduleZip(
	t *testing.T,
	module string,
	version string,
) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create(module + "@" + version + "/go.mod")
	if err == nil {
		_, err = w.Write([]byte("module " + module + "\n"))
	}
	if err == nil {
		err = z.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// putVersion uploads the three files of a version of module, the .zip first.
func putVersion(
	t *testing.T,
	env *coretest.Env,
	module string,
	version string,
) {
	t.Helper()
	for _, f := range []struct{ ext, body string }{
		{"zip", moduleZip(t, module, version)},
		{"mod", "module " + module + "\n"},
		{"info", `{"Version":"` + version + `"}`},
	} {
		if r := put(t, env, module+"/@v/"+version+"."+f.ext, f.body); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s %s .%s = %d %s", module, version, f.ext, r.Status, r.Body)
		}
	}
}

func TestAHostedVersionIsListedOnceItsThreeFilesAreThere(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "go", Format: "go", Type: meta.Hosted})
	putVersion(t, env, "example.com/lib", "v1.10.0")
	putVersion(t, env, "example.com/lib", "v1.8.0")
	putVersion(t, env, "example.com/lib/sub", "v0.1.0")
	for _, f := range []struct{ path, body string }{
		{"example.com/lib/@v/v1.9.0.info", `{"Version":"v1.9.0"}`},
		{"example.com/lib/@v/v1.9.0.mod", "module example.com/lib\n"},
		{"example.com/lib/@v/v1.11.0-beta.mod", "module example.com/lib\n"},
	} {
		if r := put(t, env, f.path, f.body); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", f.path, r.Status, r.Body)
		}
	}
	list := env.Do(t, http.MethodGet, "/repository/default/go/example.com/lib/@v/list", nil, nil)
	if list.Status != http.StatusOK || list.Body != "v1.8.0\nv1.10.0\n" {
		t.Errorf("list = %d %q, want v1.8.0 then v1.10.0: no incomplete version, no submodule", list.Status, list.Body)
	}
	if r := env.Do(t, http.MethodHead, "/repository/default/go/example.com/lib/@v/list", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD list = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go/example.com/lib/@v/v1.10.0.zip", nil, nil); r.Status != http.StatusOK || r.Body != moduleZip(t, "example.com/lib", "v1.10.0") {
		t.Errorf("GET zip = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go/example.com/lib/@v/v1.10.0.mod", nil, nil); r.Body != "module example.com/lib\n" {
		t.Errorf("GET mod = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go/example.com/Bad/@v/list", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET the list of an unescaped path = %d, want 404", r.Status)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewVersionFile(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "go", Format: "go", Type: meta.Hosted})
	if r := put(t, env, "example.com/lib/@v/v1.0.0.mod", "module example.com/lib\n"); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct{ path, body, want string }{
		"again":            {"example.com/lib/@v/v1.0.0.mod", "module example.com/lib // changed\n", "already exists"},
		"not a version":    {"example.com/lib/readme.txt", "x", "not a module version file"},
		"info not JSON":    {"example.com/lib/@v/v1.1.0.info", "v1.1.0", "naming version v1.1.0"},
		"info elsewhere":   {"example.com/lib/@v/v1.1.0.info", `{"Version":"v1.2.0"}`, "naming version v1.1.0"},
		"mod of another":   {"example.com/lib/@v/v1.1.0.mod", "module example.com/other\n", "declare module example.com/lib"},
		"uncanonical":      {"example.com/lib/@v/v1.1.info", `{"Version":"v1.1"}`, "not a module version file"},
		"major mismatched": {"example.com/lib/@v/v2.0.0.zip", "zip", "not a module version file"},
		"zip not a zip":    {"example.com/lib/@v/v1.1.0.zip", "zip", "not a module zip"},
		"zip of another":   {"example.com/lib/@v/v1.1.0.zip", moduleZip(t, "example.com/other", "v1.1.0"), "not a module zip"},
	} {
		if r := put(t, env, c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go/example.com/lib/@v/v1.0.0.mod", nil, nil); r.Body != "module example.com/lib\n" {
		t.Errorf("the first upload was replaced: %q", r.Body)
	}
	// Refused whole, not cut and stored: a cut go.mod may still name the module.
	huge := "module example.com/lib\n//" + strings.Repeat("x", maxMeta) + "\n"
	if r := put(t, env, "example.com/lib/@v/v1.1.0.mod", huge); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("PUT a .mod past 1 MiB = %d %s, want 413", r.Status, r.Body)
	}
}

// goProxy serves one module the way proxy.golang.org does; down makes it fail.
func goProxy(
	t *testing.T,
	down *bool,
) *httptest.Server {
	t.Helper()
	files := map[string]string{
		"/example.com/lib/@v/list":        "v1.0.0\nv1.1.0\nv1.1\nv0.0.0-20260101000000-abcdefabcdef\n\n",
		"/example.com/old/@v/list":        "v1.0.0\nv2.0.0+incompatible\n",
		"/example.com/huge/@v/list":       strings.Repeat("v1.0.0\n", maxList/6),
		"/example.com/lib/@v/v1.1.0.info": `{"Version":"v1.1.0"}`,
		"/example.com/lib/@latest":        `{"Version":"v1.1.0"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *down {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAGroupListsTheVersionsOfAllItsRepositories(t *testing.T) {
	env := coretest.New(t, Format{})
	up := false
	hosted := env.Repository(t, meta.Repository{Name: "go", Format: "go", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "go-proxy", Format: "go", Type: meta.Proxy, RemoteURL: goProxy(t, &up).URL, MetadataMaxAge: 3600e9})
	env.Group(t, "go-all", "go", hosted, proxy)
	putVersion(t, env, "example.com/lib", "v1.2.0")
	putVersion(t, env, "example.com/lib", "v1.0.0")
	if r := env.Do(t, http.MethodGet, "/repository/default/go-all/example.com/lib/@v/list", nil, nil); r.Body != "v1.0.0\nv1.1.0\nv1.2.0\n" {
		t.Errorf("group list = %q, want each version once, in order", r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go-all/example.com/lib/@v/v1.1.0.info", nil, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, "v1.1.0") {
		t.Errorf("GET a proxied .info through the group = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go-all/example.com/old/@v/list", nil, nil); r.Body != "v1.0.0\nv2.0.0+incompatible\n" {
		t.Errorf("list of a module with a v2 without go.mod = %q, want its +incompatible version kept", r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go-proxy/example.com/huge/@v/list", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("a remote list past %d MiB = %d, want 502 rather than a list cut anywhere", maxList>>20, r.Status)
	}
	if r := put(t, env, "example.com/old/@v/v2.1.0+incompatible.info", `{"Version":"v2.1.0+incompatible"}`); r.Status != http.StatusCreated {
		t.Errorf("PUT an +incompatible version = %d %s, want 201", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/go-all/example.com/lib/@latest", nil, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, "v1.1.0") {
		t.Errorf("GET @latest through the group = %d %q, want the proxy's", r.Status, r.Body)
	}

	down := true
	dead := env.Repository(t, meta.Repository{Name: "dead", Format: "go", Type: meta.Proxy, RemoteURL: goProxy(t, &down).URL, MetadataMaxAge: 3600e9})
	env.Group(t, "dead-all", "go", dead)
	if r := env.Do(t, http.MethodGet, "/repository/default/dead-all/example.com/lib/@v/list", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("list of a group whose only member fails = %d, want 502", r.Status)
	}
}
