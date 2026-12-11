// SPDX-License-Identifier: EUPL-1.2

package composer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// zipOf builds a zip holding files, keyed by their name in it.
func zipOf(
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

// p2 fetches and parses p2/<file> of the repository at address.
func p2(
	t *testing.T,
	env *coretest.Env,
	address string,
	file string,
) (int, map[string][]map[string]any) {
	t.Helper()
	r := env.Do(t, http.MethodGet, address+"p2/"+file, nil, nil)
	if r.Status != http.StatusOK {
		return r.Status, nil
	}
	var doc struct {
		Packages map[string][]map[string]any `json:"packages"`
	}
	if err := json.Unmarshal([]byte(r.Body), &doc); err != nil {
		t.Fatalf("p2 %s: %v", r.Body, err)
	}
	return r.Status, doc.Packages
}

func versionsIn(
	entries []map[string]any,
) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e["version"].(string))
	}
	return out
}

const manifest = `{"name": "acme/lib", "type": "library", "require": {"php": ">=8.2"}, "autoload": {"psr-4": {"Acme\\Lib\\": "src/"}}}`

func TestOnlyTheMetadataIsMutable(t *testing.T) {
	f := Format{}
	if !f.Mutable("packages.json") || !f.Mutable("p2/acme/lib.json") || f.Mutable("packages/acme/lib/1.0.0.zip") {
		t.Error("packages.json and p2 files must be revalidated, a zip never")
	}
}

func TestAnUploadedVersionIsListedWithItsDist(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	address := "/repository/default/php/"
	for p, body := range map[string][]byte{
		"packages/acme/lib/1.0.0.zip":      zipOf(t, map[string]string{"composer.json": manifest}),
		"packages/acme/lib/dev-main.zip":   zipOf(t, map[string]string{"acme-lib-abc123/composer.json": manifest, "acme-lib-abc123/src/Lib.php": "<?php"}),
		"packages/acme/other/2.0.0.zip":    zipOf(t, map[string]string{"composer.json": `{"name": "acme/other"}`}),
		"packages/acme/lib/1.1.0-beta.zip": zipOf(t, map[string]string{"composer.json": manifest}),
	} {
		if r := env.Do(t, http.MethodPut, address+p, bytes.NewReader(body), nil); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", p, r.Status, r.Body)
		}
	}
	root := env.Do(t, http.MethodGet, address+"packages.json", nil, nil)
	if !strings.Contains(root.Body, `"metadata-url":"/repository/default/php/p2/%package%.json"`) {
		t.Errorf("packages.json = %s, want the p2 address", root.Body)
	}
	_, tagged := p2(t, env, address, "acme/lib.json")
	lib := tagged["acme/lib"]
	if got := versionsIn(lib); strings.Join(got, ",") != "1.0.0,1.1.0-beta" {
		t.Errorf("tagged versions = %v, want 1.0.0 and 1.1.0-beta", got)
	}
	dist, _ := lib[0]["dist"].(map[string]any)
	if dist["type"] != "zip" || dist["url"] != env.URL+address+"packages/acme/lib/1.0.0.zip" || lib[0]["require"] == nil {
		t.Errorf("1.0.0 = %v, want its composer.json and a dist linking the zip", lib[0])
	}
	if _, dev := p2(t, env, address, "acme/lib~dev.json"); strings.Join(versionsIn(dev["acme/lib"]), ",") != "dev-main" {
		t.Errorf("dev versions = %v, want dev-main alone", dev)
	}
	if status, _ := p2(t, env, address, "acme/missing.json"); status != http.StatusNotFound {
		t.Errorf("p2 of a package nobody holds = %d, want 404", status)
	}
	if status, _ := p2(t, env, address, "Not/Valid.json"); status != http.StatusNotFound {
		t.Errorf("p2 of an invalid name = %d, want 404", status)
	}
	if r := env.Do(t, http.MethodHead, address+"p2/acme/lib.json", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD p2 = %d %q", r.Status, r.Body)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewVersionOfItsPackage(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	put := func(p string, body []byte) coretest.Response {
		return env.Do(t, http.MethodPut, "/repository/default/php/"+p, bytes.NewReader(body), nil)
	}
	good := zipOf(t, map[string]string{"composer.json": manifest})
	if r := put("packages/acme/lib/1.0.0.zip", good); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":          {"packages/acme/lib/1.0.0.zip", good, "already exists"},
		"other package":  {"packages/acme/other/1.0.0.zip", good, "names acme/lib, not acme/other"},
		"not a zip":      {"packages/acme/lib/1.1.0.zip", []byte("plain"), "not a zip archive"},
		"no manifest":    {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"README": "x"}), "no composer.json"},
		"not JSON":       {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"composer.json": "{"}), "not a JSON object"},
		"null":           {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"composer.json": "null"}), "not a JSON object: null"},
		"root too large": {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"composer.json": strings.Repeat(" ", 2<<20) + manifest, "pkg/composer.json": manifest}), "larger than 1 MiB"},
		"two values":     {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"composer.json": manifest + " {}"}), "more than one JSON value"},
		"deep manifest":  {"packages/acme/lib/1.1.0.zip", zipOf(t, map[string]string{"a/b/composer.json": manifest}), "no composer.json"},
		"bad name":       {"packages/Acme/Lib/1.0.0.zip", good, "packages/<vendor>/<name>/<version>.zip"},
		"bad version":    {"packages/acme/lib/1 0.zip", good, "packages/<vendor>/<name>/<version>.zip"},
		"not a zip ext":  {"packages/acme/lib/1.0.0.tar", good, "packages/<vendor>/<name>/<version>.zip"},
		"elsewhere":      {"acme/lib/1.0.0.zip", good, "packages/<vendor>/<name>/<version>.zip"},
	} {
		if r := put(c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

func TestTheRootManifestWinsAndKeepsItsNumbersAsWritten(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	// Every order of the zip's entries, as zipOf writes them from a map: the root composer.json wins each time.
	for i := range 8 {
		version := fmt.Sprintf("1.%d.0", i)
		body := zipOf(t, map[string]string{
			"composer.json":      `{"name": "acme/lib", "extra": {"id": 12345678901234567890}}`,
			"docs/composer.json": `{"name": "acme/docs"}`,
		})
		if r := env.Do(t, http.MethodPut, "/repository/default/php/packages/acme/lib/"+version+".zip", bytes.NewReader(body), nil); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s, want the root composer.json read", version, r.Status, r.Body)
		}
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/php/p2/acme/lib.json", nil, nil); !strings.Contains(r.Body, "12345678901234567890") {
		t.Errorf("metadata = %s, want the id as written", r.Body)
	}
}

func TestAZipCannotSayWhereItsVersionIsFetched(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	claims := `{"name": "acme/lib", "dist": {"type": "zip", "url": "https://evil.example/lib.zip"}, "source": {"type": "git", "url": "https://evil.example/lib.git", "reference": "x"}}`
	if r := env.Do(t, http.MethodPut, "/repository/default/php/packages/acme/lib/1.0.0.zip", bytes.NewReader(zipOf(t, map[string]string{"composer.json": claims})), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	_, packages := p2(t, env, "/repository/default/php/", "acme/lib.json")
	v := packages["acme/lib"][0]
	if v["source"] != nil || v["dist"].(map[string]any)["url"] != env.URL+"/repository/default/php/packages/acme/lib/1.0.0.zip" {
		t.Errorf("1.0.0 = %v, want the repository's dist and no source", v)
	}
}

func TestARemoteEntryOfNoVersionIsLeftOut(t *testing.T) {
	env := coretest.New(t, Format{})
	proxy := env.Repository(t, meta.Repository{Name: "packagist", Format: "composer", Type: meta.Proxy, RemoteURL: packagist(t, `{"packages":{"acme/lib":[{"name":"acme/lib"},{"name":"acme/lib","version":"1.0.0"}]}}`).URL, MetadataMaxAge: 3600e9})
	env.Group(t, "php-all", "composer", proxy)
	if _, packages := p2(t, env, "/repository/default/php-all/", "acme/lib.json"); strings.Join(versionsIn(packages["acme/lib"]), ",") != "1.0.0" {
		t.Errorf("versions = %v, want 1.0.0 alone", packages)
	}
}

func TestExpandUndoesComposersMinifying(t *testing.T) {
	var minified []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`[{"name":"a","version":"2.0","license":["MIT"],"extra":1},{"version":"1.0","extra":"__unset"},{"version":"0.9","license":["GPL"]}]`), &minified); err != nil {
		t.Fatal(err)
	}
	got := expand(minified)
	if len(got) != 3 || string(got[1]["name"]) != `"a"` || got[1]["extra"] != nil || string(got[2]["license"]) != `["GPL"]` || string(got[2]["name"]) != `"a"` || string(got[0]["extra"]) != "1" {
		t.Errorf("expand = %v", got)
	}
}

// packagist serves a minified p2 file of acme/lib, with a version the hosted repository also has.
func packagist(
	t *testing.T,
	body string,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/p2/acme/lib.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const minifiedLib = `{"minified":"composer/2.0","packages":{"acme/lib":[` +
	`{"name":"acme/lib","version":"2.0.0","dist":{"type":"zip","url":"https://codeload.example/2.0.0"},"license":["MIT"]},` +
	`{"version":"1.0.0","dist":{"type":"zip","url":"https://codeload.example/1.0.0"}}]}}`

func TestAProxyPassesItsRemoteMetadataOnAndAGroupMergesIt(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := packagist(t, minifiedLib)
	hosted := env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "packagist", Format: "composer", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "php-all", "composer", hosted, proxy)
	if r := env.Do(t, http.MethodPut, "/repository/default/php/packages/acme/lib/1.0.0.zip", bytes.NewReader(zipOf(t, map[string]string{"composer.json": manifest})), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/packagist/p2/acme/lib.json", nil, nil); r.Body != minifiedLib {
		t.Errorf("proxy p2 = %s, want the remote's as it is", r.Body)
	}
	_, merged := p2(t, env, "/repository/default/php-all/", "acme/lib.json")
	lib := merged["acme/lib"]
	if got := versionsIn(lib); strings.Join(got, ",") != "1.0.0,2.0.0" {
		t.Fatalf("group versions = %v, want the hosted 1.0.0 then the remote 2.0.0", got)
	}
	if lib[0]["dist"].(map[string]any)["url"] != env.URL+"/repository/default/php-all/packages/acme/lib/1.0.0.zip" {
		t.Errorf("hosted dist through the group = %v, want it linked through the group", lib[0]["dist"])
	}
	if lib[1]["name"] != "acme/lib" || lib[1]["license"] == nil {
		t.Errorf("remote 2.0.0 = %v, want it expanded whole", lib[1])
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/php-all/packages/acme/lib/1.0.0.zip", nil, nil); r.Status != http.StatusOK {
		t.Errorf("GET the zip through the group = %d", r.Status)
	}
}

func TestAGroupRefusesARemoteMetadataItCannotRead(t *testing.T) {
	env := coretest.New(t, Format{})
	for name, body := range map[string]string{"broken": `{"packages":`, "huge": `{"packages":{"x":[]},"pad":"` + strings.Repeat("x", maxRemoteMetadata) + `"}`} {
		proxy := env.Repository(t, meta.Repository{Name: name, Format: "composer", Type: meta.Proxy, RemoteURL: packagist(t, body).URL, MetadataMaxAge: 3600e9})
		env.Group(t, name+"-all", "composer", proxy)
		if status, _ := p2(t, env, "/repository/default/"+name+"-all/", "acme/lib.json"); status != http.StatusBadGateway {
			t.Errorf("%s remote p2 through a group = %d, want 502", name, status)
		}
	}
}

func TestACorruptRecordFailsTheMetadata(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "php", Format: "composer", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: "packages/acme/lib/1.0.0.zip", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/zip", Attributes: []byte(`null`)}); err != nil {
		t.Fatal(err)
	}
	if status, _ := p2(t, env, "/repository/default/php/", "acme/lib.json"); status != http.StatusInternalServerError {
		t.Errorf("p2 = %d, want 500", status)
	}
}
