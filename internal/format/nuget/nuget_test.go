// SPDX-License-Identifier: EUPL-1.2

package nuget

import (
	"archive/zip"
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// nupkg builds a package holding files, keyed by their name in it.
func nupkg(
	t *testing.T,
	files map[string]string,
) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, content := range files {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(content))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func nuspec(
	id string,
	version string,
) string {
	return `<?xml version="1.0"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>` + id + `</id><version>` + version + `</version><authors>a</authors></metadata></package>`
}

// pushTo sends pkg as dotnet nuget push does: a multipart form with the package as its one file part.
func pushTo(
	t *testing.T,
	env *coretest.Env,
	address string,
	pkg []byte,
) coretest.Response {
	t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	part, err := form.CreateFormFile("package", "package.nupkg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(pkg)
	_ = form.Close()
	return env.Do(t, http.MethodPut, address+"api/v2/package/", &b, http.Header{"Content-Type": {form.FormDataContentType()}})
}

func TestVersionsAreNormalizedAsNuGetFilesThem(t *testing.T) {
	for in, want := range map[string]string{"1.0": "1.0.0", "01.002.3": "1.2.3", "1.2.3.0": "1.2.3", "1.2.3.4": "1.2.3.4", "1.0.0-Beta.1+build": "1.0.0-beta.1", "2.0.0+meta": "2.0.0"} {
		if got, ok := normalize(in); !ok || got != want {
			t.Errorf("normalize(%s) = %s %v, want %s", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "1", "v1.0", "1.0.0-", "1.2.3.4.5", "99999999999.0"} {
		if _, ok := normalize(bad); ok {
			t.Errorf("normalize(%q) accepted", bad)
		}
	}
	f := Format{}
	if !f.Mutable("index.json") || !f.Mutable("v3-flatcontainer/a/index.json") || f.Mutable(nupkgPath("A", "1.0.0")) || f.Name() != "nuget" {
		t.Error("the service index and version lists must be revalidated, a package never")
	}
}

func TestAPushedPackageIsListedAndServed(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "dotnet", Format: "nuget", Type: meta.Hosted})
	address := "/repository/default/dotnet/"
	pkg := nupkg(t, map[string]string{"Acme.Lib.nuspec": nuspec("Acme.Lib", "1.0"), "lib/net10.0/Acme.Lib.dll": "dll"})
	if r := pushTo(t, env, address, pkg); r.Status != http.StatusCreated {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	if r := pushTo(t, env, address, nupkg(t, map[string]string{"Acme.Lib.nuspec": nuspec("Acme.Lib", "2.0.0-RC.1")})); r.Status != http.StatusCreated {
		t.Fatalf("push 2.0.0-rc.1 = %d %s", r.Status, r.Body)
	}
	index := env.Do(t, http.MethodGet, address+"index.json", nil, nil)
	if !strings.Contains(index.Body, `"@id":"`+env.URL+address+`v3-flatcontainer/","@type":"PackageBaseAddress/3.0.0"`) || !strings.Contains(index.Body, `"PackagePublish/2.0.0"`) {
		t.Errorf("service index = %s", index.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"v3-flatcontainer/acme.lib/index.json", nil, nil); strings.TrimSpace(r.Body) != `{"versions":["1.0.0","2.0.0-rc.1"]}` {
		t.Errorf("versions = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"v3-flatcontainer/acme.lib/1.0.0/acme.lib.1.0.0.nupkg", nil, nil); r.Status != http.StatusOK || r.Body != string(pkg) {
		t.Errorf("nupkg = %d", r.Status)
	}
	// The flat container names a .nuspec by the id alone.
	if r := env.Do(t, http.MethodGet, address+"v3-flatcontainer/acme.lib/1.0.0/acme.lib.nuspec", nil, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, "<id>Acme.Lib</id>") {
		t.Errorf("nuspec = %d %s", r.Status, r.Body)
	}
	for _, p := range []string{"acme.lib/1.0.0/acme.lib.1.0.0.nuspec", "acme.lib/3.0.0/acme.lib.nuspec", "Acme.Lib/1.0.0/Acme.Lib.nuspec", "acme.lib/acme.lib.nuspec"} {
		if r := env.Do(t, http.MethodGet, address+"v3-flatcontainer/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.Status)
		}
	}
	for p, want := range map[string]int{"v3-flatcontainer/missing/index.json": 404, "v3-flatcontainer/Acme.Lib/index.json": 404, "v3-flatcontainer/bad!id/index.json": 404} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != want {
			t.Errorf("GET %s = %d, want %d", p, r.Status, want)
		}
	}
	for _, p := range []string{"index.json", "v3-flatcontainer/acme.lib/index.json"} {
		if r := env.Do(t, http.MethodHead, address+p, nil, nil); r.Status != http.StatusOK || r.Body != "" {
			t.Errorf("HEAD %s = %d %q", p, r.Status, r.Body)
		}
	}
	if r := env.Do(t, http.MethodPut, address+"v3-flatcontainer/x/1.0.0/x.1.0.0.nupkg", strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed {
		t.Errorf("PUT under the base address = %d, want 405", r.Status)
	}
}

func TestAPushIsRefusedUnlessItIsANewValidPackage(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "dotnet", Format: "nuget", Type: meta.Hosted})
	address := "/repository/default/dotnet/"
	good := nupkg(t, map[string]string{"a.nuspec": nuspec("A", "1.0.0")})
	if r := pushTo(t, env, address, good); r.Status != http.StatusCreated {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	if r := pushTo(t, env, address, nupkg(t, map[string]string{"a.nuspec": nuspec("a", "1.0.0.0")})); r.Status != http.StatusConflict || !strings.Contains(r.Body, "already exists") {
		t.Errorf("the same version, written otherwise = %d %s, want 409", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		pkg  []byte
		want string
	}{
		"not a zip":   {[]byte("plain"), "not a zip archive"},
		"no nuspec":   {nupkg(t, map[string]string{"lib/a.dll": "x"}), "no .nuspec"},
		"deep nuspec": {nupkg(t, map[string]string{"x/a.nuspec": nuspec("A", "1.0.0")}), "no .nuspec"},
		"not XML":     {nupkg(t, map[string]string{"a.nuspec": "<package"}), "not valid XML"},
		"empty":       {nupkg(t, map[string]string{"a.nuspec": ""}), "not valid XML"},
		"a DTD":       {nupkg(t, map[string]string{"a.nuspec": `<?xml version="1.0"?><!DOCTYPE package [<!ENTITY x "y">]>` + strings.TrimPrefix(nuspec("A", "1.0.0"), `<?xml version="1.0"?>`)}), "declares a DTD"},
		"bad id":      {nupkg(t, map[string]string{"a.nuspec": nuspec("a b", "1.0.0")}), "invalid package id"},
		"long id":     {nupkg(t, map[string]string{"a.nuspec": nuspec(strings.Repeat("a", 101), "1.0.0")}), "invalid package id"},
		"bad version": {nupkg(t, map[string]string{"a.nuspec": nuspec("A", "one")}), "invalid version"},
	} {
		if r := pushTo(t, env, address, c.pkg); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: push = %d %s, want 400 with %q", name, r.Status, r.Body, c.want)
		}
	}
	if r := env.Do(t, http.MethodPut, address+"api/v2/package", strings.NewReader("x"), nil); r.Status != http.StatusBadRequest {
		t.Errorf("a push that is no form = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodPut, address+"api/v2/package", strings.NewReader("--b--\r\n"), http.Header{"Content-Type": {"multipart/form-data; boundary=b"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a form of no part = %d, want 400", r.Status)
	}
}

// nugetOrg serves a service index whose package base address lies under /flat/, like nuget.org's.
func nugetOrg(
	t *testing.T,
	versions string,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v3/index.json":
			_, _ = w.Write([]byte(`{"version":"3.0.0","resources":[{"@id":"` + srv.URL + `/search","@type":"SearchQueryService"},{"@id":"` + srv.URL + `/flat","@type":"PackageBaseAddress/3.0.0"}]}`))
		case "/flat/newtonsoft.json/index.json":
			_, _ = w.Write([]byte(versions))
		case "/flat/newtonsoft.json/13.0.3/newtonsoft.json.13.0.3.nupkg":
			_, _ = w.Write([]byte("remote nupkg"))
		case "/flat/newtonsoft.json/12.0.1/newtonsoft.json.nuspec":
			_, _ = w.Write([]byte("<package>remote</package>"))
		case "/flat/newtonsoft.json/11.0.1/newtonsoft.json.nuspec":
			// An empty answer.
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyFetchesFromItsRemoteAndAGroupMergesTheVersions(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "dotnet", Format: "nuget", Type: meta.Hosted})
	if r := pushTo(t, env, "/repository/default/dotnet/", nupkg(t, map[string]string{"n.nuspec": nuspec("Newtonsoft.Json", "13.0.3")})); r.Status != http.StatusCreated {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	remote := nugetOrg(t, `{"versions":["12.0.1","13.0.3"]}`)
	proxy := env.Repository(t, meta.Repository{Name: "nuget-org", Format: "nuget", Type: meta.Proxy, RemoteURL: remote.URL + "/v3/index.json", MetadataMaxAge: 3600e9})
	group := env.Group(t, "dotnet-all", "nuget", hosted, proxy)
	if r := env.Do(t, http.MethodGet, "/repository/default/nuget-org/v3-flatcontainer/newtonsoft.json/13.0.3/newtonsoft.json.13.0.3.nupkg", nil, nil); r.Status != http.StatusOK || r.Body != "remote nupkg" {
		t.Errorf("proxied nupkg = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/"+group.Name+"/v3-flatcontainer/newtonsoft.json/index.json", nil, nil); strings.TrimSpace(r.Body) != `{"versions":["13.0.3","12.0.1"]}` {
		t.Errorf("merged versions = %d %s, want the hosted 13.0.3 then the remote 12.0.1", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/nuget-org/index.json", nil, nil); !strings.Contains(r.Body, "PackageBaseAddress") || strings.Contains(r.Body, "PackagePublish") {
		t.Errorf("a proxy's service index = %s, want reads only", r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/"+group.Name+"/v3-flatcontainer/newtonsoft.json/11.0.1/newtonsoft.json.nuspec", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an empty remote .nuspec = %d %q, want 404", r.Status, r.Body)
	}
	for p, want := range map[string]string{"13.0.3/newtonsoft.json.nuspec": "<id>Newtonsoft.Json</id>", "12.0.1/newtonsoft.json.nuspec": "<package>remote</package>"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/"+group.Name+"/v3-flatcontainer/newtonsoft.json/"+p, nil, nil); !strings.Contains(r.Body, want) {
			t.Errorf("nuspec %s through the group = %d %s, want %q", p, r.Status, r.Body, want)
		}
	}
	for _, p := range []string{"elsewhere.txt", "v3-flatcontainer/newtonsoft.json/13.0.3/other.nupkg", "v3-flatcontainer/Newtonsoft.Json/index.json", "v3-flatcontainer/a/b/c/d"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/nuget-org/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("a proxy path %s that is no package's = %d, want 404", p, r.Status)
		}
	}
}

func TestAProxyWithoutABaseAddressOrWithABadListFails(t *testing.T) {
	env := coretest.New(t, Format{})
	for name, index := range map[string]string{"bare": `{"resources":[]}`, "broken-index": `{`, "absent": ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if index == "" {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(index))
		}))
		t.Cleanup(srv.Close)
		env.Repository(t, meta.Repository{Name: name, Format: "nuget", Type: meta.Proxy, RemoteURL: srv.URL, MetadataMaxAge: 3600e9})
		if r := env.Do(t, http.MethodGet, "/repository/default/"+name+"/v3-flatcontainer/newtonsoft.json/13.0.3/newtonsoft.json.13.0.3.nupkg", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("%s: download from a remote of no base address = %d, want 502", name, r.Status)
		}
	}
	for name, body := range map[string]string{"broken": `{"versions":`, "huge": `{"versions":["` + strings.Repeat("x", maxRemoteList) + `"]}`} {
		proxy := env.Repository(t, meta.Repository{Name: name, Format: "nuget", Type: meta.Proxy, RemoteURL: nugetOrg(t, body).URL + "/v3/index.json", MetadataMaxAge: 3600e9})
		env.Group(t, name+"-all", "nuget", proxy)
		if r := env.Do(t, http.MethodGet, "/repository/default/"+name+"-all/v3-flatcontainer/newtonsoft.json/index.json", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("%s remote list through a group = %d, want 502", name, r.Status)
		}
	}
}

func TestAnUnreadableRecordFailsTheVersions(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "dotnet", Format: "nuget", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: nupkgPath("a", "1.0.0"), Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/octet-stream", Attributes: []byte(`"text"`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: nupkgPath("b", "1.0.0"), Blob: blob.Info{Digest: blob.Digest(strings.Repeat("b", 64)), Size: 1}, ContentType: "application/octet-stream", Attributes: []byte(`{"version":"1.0.0"}`)}); err != nil {
		t.Fatal(err)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/dotnet/v3-flatcontainer/b/1.0.0/b.nuspec", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the .nuspec of a record keeping none = %d, want 404", r.Status)
	}
	for _, p := range []string{"a/index.json", "a/1.0.0/a.nuspec"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/dotnet/v3-flatcontainer/"+p, nil, nil); r.Status != http.StatusInternalServerError {
			t.Errorf("%s = %d, want 500", p, r.Status)
		}
	}
}

func TestAPutOutOfThePushAddressSaysWhatIsAllowed(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "dotnet", Format: "nuget", Type: meta.Hosted})
	if r := env.Do(t, http.MethodPut, "/repository/default/dotnet/v3-flatcontainer/a/1.0.0/a.1.0.0.nupkg", strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") != "GET, HEAD, DELETE" {
		t.Errorf("PUT = %d, Allow %q", r.Status, r.Header.Get("Allow"))
	}
}
