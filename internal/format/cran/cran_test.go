// SPDX-License-Identifier: EUPL-1.2

package cran

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/dcf"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// sourcePackage is the archive R CMD build makes of a package whose DESCRIPTION is description.
func sourcePackage(
	t *testing.T,
	folder string,
	description string,
) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, content := range map[string]string{folder + "/DESCRIPTION": description, folder + "/R/hello.R": "hello <- function() 1\n"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(content))
	}
	_ = tw.Close()
	_ = gz.Close()
	return b.Bytes()
}

func description(
	name string,
	version string,
) string {
	return "Package: " + name + "\nTitle: Says hello\nVersion: " + version + "\nImports: cli,\n    rlang (>= 1.1.0)\nLicense: EUPL-1.2\nNeedsCompilation: no\nAuthor: someone\n"
}

// index fetches the PACKAGES of the repository at address, gzipped when gz, and parses it.
func index(
	t *testing.T,
	env *coretest.Env,
	address string,
	gz bool,
) []dcf.Paragraph {
	t.Helper()
	name := "PACKAGES"
	if gz {
		name += ".gz"
	}
	resp := env.Do(t, http.MethodGet, address+"src/contrib/"+name, nil, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", name, resp.Status, resp.Body)
	}
	var body io.Reader = strings.NewReader(resp.Body)
	if gz {
		zr, err := gzip.NewReader(body)
		if err != nil {
			t.Fatal(err)
		}
		body = zr
	}
	paragraphs, err := dcf.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	return paragraphs
}

func names(
	paragraphs []dcf.Paragraph,
) []string {
	var out []string
	for _, p := range paragraphs {
		out = append(out, p.Get("Package")+" "+p.Get("Version"))
	}
	return out
}

func TestOnlyTheIndexesAreMutable(t *testing.T) {
	f := Format{}
	for _, p := range []string{"src/contrib/PACKAGES", "src/contrib/PACKAGES.gz", "bin/windows/contrib/4.6/PACKAGES.rds"} {
		if !f.Mutable(p) {
			t.Errorf("%s must be revalidated", p)
		}
	}
	if f.Mutable("src/contrib/hello_1.0.0.tar.gz") {
		t.Error("a package must never be revalidated")
	}
}

func TestAnUploadedPackageIsListedWithItsDescription(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "r", Format: "r", Type: meta.Hosted})
	address := "/repository/default/r/"
	pkg := sourcePackage(t, "hello", description("hello", "1.0-2"))
	if r := env.Do(t, http.MethodPut, address+"src/contrib/hello_1.0-2.tar.gz", bytes.NewReader(pkg), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for _, gz := range []bool{false, true} {
		got := index(t, env, address, gz)
		want := dcf.Paragraph{
			{Name: "Package", Value: "hello"},
			{Name: "Version", Value: "1.0-2"},
			{Name: "Imports", Value: "cli,\n    rlang (>= 1.1.0)"},
			{Name: "License", Value: "EUPL-1.2"},
			{Name: "NeedsCompilation", Value: "no"},
		}
		if len(got) != 1 || len(got[0]) != len(want) {
			t.Fatalf("PACKAGES (gzipped %v) = %q, want %q", gz, got, want)
		}
		for i := range want {
			if got[0][i] != want[i] {
				t.Errorf("PACKAGES field %d = %q, want %q", i, got[0][i], want[i])
			}
		}
	}
	if r := env.Do(t, http.MethodGet, address+"src/contrib/PACKAGES.rds", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET PACKAGES.rds = %d, want 404 so R reads PACKAGES.gz", r.Status)
	}
	if r := env.Do(t, http.MethodHead, address+"src/contrib/PACKAGES", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD PACKAGES = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"src/contrib/hello_1.0-2.tar.gz", nil, nil); r.Body != string(pkg) {
		t.Errorf("GET the package = %d, %d bytes", r.Status, len(r.Body))
	}
	if r := env.Do(t, http.MethodDelete, address+"src/contrib/hello_1.0-2.tar.gz", nil, nil); r.Status != http.StatusNoContent {
		t.Fatalf("DELETE = %d", r.Status)
	}
	if got := index(t, env, address, false); len(got) != 0 {
		t.Errorf("PACKAGES after the delete = %q, want nothing", got)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewPackageAtItsName(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "r", Format: "r", Type: meta.Hosted})
	put := func(p string, body []byte) coretest.Response {
		return env.Do(t, http.MethodPut, "/repository/default/r/"+p, bytes.NewReader(body), nil)
	}
	good := sourcePackage(t, "hello", description("hello", "1.0.0"))
	if r := put("src/contrib/hello_1.0.0.tar.gz", good); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":             {"src/contrib/hello_1.0.0.tar.gz", good, "already exists"},
		"elsewhere":         {"hello_1.1.0.tar.gz", good, "src/contrib/<package>_<version>.tar.gz"},
		"a binary":          {"src/contrib/hello_1.1.0.zip", good, "src/contrib/<package>_<version>.tar.gz"},
		"one-number":        {"src/contrib/hello_1.tar.gz", good, "src/contrib/<package>_<version>.tar.gz"},
		"another version":   {"src/contrib/hello_1.1.0.tar.gz", good, "names hello 1.0.0, not hello 1.1.0"},
		"no DESCRIPTION":    {"src/contrib/hello_1.1.0.tar.gz", []byte("plain"), "not a gzipped archive"},
		"two paragraphs":    {"src/contrib/hello_1.1.0.tar.gz", sourcePackage(t, "hello", description("hello", "1.1.0")+"\nPackage: other\n"), "has 2 paragraphs"},
		"not a DESCRIPTION": {"src/contrib/hello_1.1.0.tar.gz", sourcePackage(t, "hello", "not a field\n"), "not valid"},
	} {
		if r := put(c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

// cranMirror serves a PACKAGES of two packages and one of their files; down makes it fail.
func cranMirror(
	t *testing.T,
	packages string,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/src/contrib/PACKAGES":
			_, _ = w.Write([]byte(packages))
		case "/src/contrib/praise_1.0.0.tar.gz":
			_, _ = w.Write([]byte("praise"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAGroupMergesItsPackagesFirstListingWinning(t *testing.T) {
	env := coretest.New(t, Format{})
	mirror := cranMirror(t, "Package: praise\nVersion: 1.0.0\nLicense: MIT\n\nPackage: hello\nVersion: 1.0.0\nLicense: theirs\n")
	hosted := env.Repository(t, meta.Repository{Name: "r", Format: "r", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "cran", Format: "r", Type: meta.Proxy, RemoteURL: mirror.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "r-all", "r", hosted, proxy)
	if r := env.Do(t, http.MethodPut, "/repository/default/r/src/contrib/hello_1.0.0.tar.gz", bytes.NewReader(sourcePackage(t, "hello", description("hello", "1.0.0"))), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	got := index(t, env, "/repository/default/r-all/", false)
	if strings.Join(names(got), ", ") != "hello 1.0.0, praise 1.0.0" || got[0].Get("License") != "EUPL-1.2" {
		t.Errorf("group PACKAGES = %q, want hello (the hosted one) then praise, by name", got)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/r-all/src/contrib/praise_1.0.0.tar.gz", nil, nil); r.Body != "praise" {
		t.Errorf("GET a proxied package through the group = %d %q", r.Status, r.Body)
	}
}

func TestAProxyRefusesAPackagesFileThatDoesNotParse(t *testing.T) {
	env := coretest.New(t, Format{})
	mirror := cranMirror(t, "not a field\n")
	env.Repository(t, meta.Repository{Name: "cran", Format: "r", Type: meta.Proxy, RemoteURL: mirror.URL, MetadataMaxAge: 3600e9})
	if r := env.Do(t, http.MethodGet, "/repository/default/cran/src/contrib/PACKAGES", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("GET PACKAGES of a broken remote = %d, want 502", r.Status)
	}
}

func TestAProxyRefusesAPackagesFilePastItsLimit(t *testing.T) {
	env := coretest.New(t, Format{})
	mirror := cranMirror(t, "Package: a\nVersion: 1.0\nDescription: "+strings.Repeat("x", maxRemoteIndex)+"\n")
	env.Repository(t, meta.Repository{Name: "cran", Format: "r", Type: meta.Proxy, RemoteURL: mirror.URL, MetadataMaxAge: 3600e9})
	if r := env.Do(t, http.MethodGet, "/repository/default/cran/src/contrib/PACKAGES", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("GET a PACKAGES past %d MiB = %d, want 502 rather than one cut anywhere", maxRemoteIndex>>20, r.Status)
	}
}

func TestACorruptRecordFailsTheIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "r", Format: "r", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: "src/contrib/hello_1.0.0.tar.gz", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/gzip", Attributes: []byte(`[1]`)}); err != nil {
		t.Fatal(err)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/r/src/contrib/PACKAGES", nil, nil); r.Status != http.StatusInternalServerError {
		t.Errorf("GET PACKAGES = %d, want 500", r.Status)
	}
}
