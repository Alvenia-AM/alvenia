// SPDX-License-Identifier: EUPL-1.2

package swift

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	manifest5 = "// swift-tools-version:5.9\nimport PackageDescription\nlet package = Package(name: \"LinkedList\")\n"
	manifest4 = "// swift-tools-version:4.2\nimport PackageDescription\nlet package = Package(name: \"LinkedList\")\n"
)

// sourceArchive is a zip as swift package archive-source lays it: the package's files in one top folder.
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

// release is the multipart form swift package-registry publish sends, its archive in base64 when asked.
func formOf(
	t *testing.T,
	zipped []byte,
	metadata string,
	signature []byte,
	base64Archive bool,
) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	header := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="source-archive"`}, "Content-Type": {"application/zip"}}
	body := zipped
	if base64Archive {
		header.Set("Content-Transfer-Encoding", "base64")
		body = []byte(base64.StdEncoding.EncodeToString(zipped))
	}
	part, err := m.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(body)
	if metadata != "" {
		part, _ = m.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="metadata"`}, "Content-Type": {"application/json"}})
		_, _ = part.Write([]byte(metadata))
	}
	if signature != nil {
		part, _ = m.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="source-archive-signature"`}, "Content-Type": {"application/octet-stream"}})
		_, _ = part.Write(signature)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return &b, m.FormDataContentType()
}

func newHosted(
	t *testing.T,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "swift", Format: Name, Type: meta.Hosted})
	return env
}

func publishRelease(
	t *testing.T,
	env *coretest.Env,
	path string,
	body *bytes.Buffer,
	contentType string,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPut, "/repository/default/swift/"+path, body, http.Header{"Content-Type": {contentType}, "X-Swift-Package-Signature-Format": {"cms-1.0.0"}})
}

func TestAPublishedReleaseIsListedDescribedAndServed(t *testing.T) {
	env := newHosted(t)
	zipped := zipOf(t, map[string]string{"LinkedList/Package.swift": manifest5, "LinkedList/Package@swift-4.2.swift": manifest4, "LinkedList/Sources/LinkedList/List.swift": "struct List {}"})
	body, ct := formOf(t, zipped, `{"repositoryURLs": ["https://github.com/mona/LinkedList"]}`, []byte("signed"), false)
	r := publishRelease(t, env, "Mona/LinkedList/1.1.1", body, ct)
	if r.Status != http.StatusCreated || r.Header.Get("Content-Version") != "1" || !strings.HasSuffix(r.Header.Get("Location"), "/repository/default/swift/Mona/LinkedList/1.1.1") {
		t.Fatalf("publish = %d %v %s", r.Status, r.Header, r.Body)
	}
	other, ct := formOf(t, zipOf(t, map[string]string{"Package.swift": manifest5}), "", nil, true)
	if r := publishRelease(t, env, "mona/linkedlist/1.0.0", other, ct); r.Status != http.StatusCreated {
		t.Fatalf("publish an archive in base64 = %d %s", r.Status, r.Body)
	}
	// Scopes and names compare case-insensitively.
	list := env.Do(t, http.MethodGet, "/repository/default/swift/MONA/linkedlist", nil, nil)
	if list.Status != http.StatusOK || list.Body != `{"releases":{"1.0.0":{},"1.1.1":{}}}`+"\n" || !strings.Contains(list.Header.Get("Link"), `/1.1.1>; rel="latest-version"`) {
		t.Errorf("releases = %d %s %v", list.Status, list.Body, list.Header)
	}
	var described struct {
		ID        string `json:"id"`
		Version   string `json:"version"`
		Resources []struct {
			Name     string `json:"name"`
			Checksum string `json:"checksum"`
			Signing  struct {
				Signature string `json:"signatureBase64Encoded"`
				Format    string `json:"signatureFormat"`
			} `json:"signing"`
		} `json:"resources"`
		Metadata struct {
			RepositoryURLs []string `json:"repositoryURLs"`
		} `json:"metadata"`
		PublishedAt string `json:"publishedAt"`
	}
	sum := sha256.Sum256(zipped)
	if err := json.Unmarshal([]byte(env.Do(t, http.MethodGet, "/repository/default/swift/mona/LinkedList/1.1.1", nil, nil).Body), &described); err != nil {
		t.Fatal(err)
	}
	if described.ID != "Mona.LinkedList" || described.Version != "1.1.1" || len(described.Resources) != 1 || described.Resources[0].Name != "source-archive" ||
		described.Resources[0].Checksum != hex.EncodeToString(sum[:]) || described.Resources[0].Signing.Signature != base64.StdEncoding.EncodeToString([]byte("signed")) ||
		described.Resources[0].Signing.Format != "cms-1.0.0" || len(described.Metadata.RepositoryURLs) != 1 || described.PublishedAt == "" {
		t.Errorf("release = %+v", described)
	}
	m := env.Do(t, http.MethodGet, "/repository/default/swift/mona/LinkedList/1.1.1/Package.swift", nil, nil)
	if m.Body != manifest5 || m.Header.Get("Content-Type") != "text/x-swift" || !strings.Contains(m.Header.Get("Link"), `filename="Package@swift-4.2.swift"; swift-tools-version="4.2"`) {
		t.Errorf("Package.swift = %q %v", m.Body, m.Header)
	}
	if m := env.Do(t, http.MethodGet, "/repository/default/swift/mona/LinkedList/1.1.1/Package.swift?swift-version=4.2", nil, nil); m.Body != manifest4 {
		t.Errorf("the manifest for Swift 4.2 = %d %q", m.Status, m.Body)
	}
	// No manifest for that version: the specification's redirect to Package.swift.
	if m := env.Do(t, http.MethodGet, "/repository/default/swift/mona/LinkedList/1.1.1/Package.swift?swift-version=6.0", nil, nil); m.Status != http.StatusSeeOther || !strings.HasSuffix(m.Header.Get("Location"), "/mona/LinkedList/1.1.1/Package.swift") {
		t.Errorf("a manifest for a version it has none for = %d %v", m.Status, m.Header)
	}
	a := env.Do(t, http.MethodGet, "/repository/default/swift/mona/LinkedList/1.1.1.zip", nil, nil)
	if a.Body != string(zipped) || !strings.Contains(a.Header.Get("Content-Disposition"), `filename="LinkedList-1.1.1.zip"`) {
		t.Errorf("source archive = %d %v", a.Status, a.Header)
	}
}

func TestAReleaseIsRefusedUnlessItIsANewOneWithAManifest(t *testing.T) {
	env := newHosted(t)
	good := zipOf(t, map[string]string{"LinkedList/Package.swift": manifest5})
	body, ct := formOf(t, good, "", nil, false)
	if r := publishRelease(t, env, "mona/LinkedList/1.0.0", body, ct); r.Status != http.StatusCreated {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path    string
		archive []byte
		meta    string
		status  int
		want    string
	}{
		"again":                 {"mona/LinkedList/1.0.0", good, "", http.StatusConflict, "already exists"},
		"no manifest":           {"mona/LinkedList/2.0.0", zipOf(t, map[string]string{"LinkedList/README.md": "x"}), "", http.StatusUnprocessableEntity, "Package.swift"},
		"manifests apart":       {"mona/LinkedList/2.0.0", zipOf(t, map[string]string{"a/Package.swift": manifest5, "b/Package@swift-4.2.swift": manifest4}), "", http.StatusUnprocessableEntity, "several folders"},
		"too deep":              {"mona/LinkedList/2.0.0", zipOf(t, map[string]string{"a/b/Package.swift": manifest5}), "", http.StatusUnprocessableEntity, "Package.swift"},
		"not a zip":             {"mona/LinkedList/2.0.0", []byte("plain"), "", http.StatusUnprocessableEntity, "not a zip"},
		"metadata not JSON":     {"mona/LinkedList/2.0.0", good, "[1, 2]", http.StatusUnprocessableEntity, "metadata"},
		"a bad version":         {"mona/LinkedList/latest", good, "", http.StatusNotFound, "not a path"},
		"a scope with a hyphen": {"-mona/LinkedList/2.0.0", good, "", http.StatusNotFound, "not a path"},
	} {
		body, ct := formOf(t, c.archive, c.meta, nil, false)
		if r := publishRelease(t, env, c.path, body, ct); r.Status != c.status || !strings.Contains(r.Body, c.want) || r.Header.Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: PUT %s = %d %s, want %d with %q as a problem", name, c.path, r.Status, r.Body, c.status, c.want)
		}
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/swift/mona/LinkedList/3.0.0", strings.NewReader("{}"), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusUnsupportedMediaType {
		t.Errorf("a release not in a form = %d, want 415", r.Status)
	}
	for p, want := range map[string]int{"mona/Other": http.StatusNotFound, "mona/LinkedList/9.9.9": http.StatusNotFound, "mona/LinkedList/9.9.9.zip": http.StatusNotFound, "mona/LinkedList/1.0.0/Other.swift": http.StatusNotFound} {
		if r := env.Do(t, http.MethodGet, "/repository/default/swift/"+p, nil, nil); r.Status != want {
			t.Errorf("GET %s = %d, want %d", p, r.Status, want)
		}
	}
	if r := env.Do(t, http.MethodDelete, "/repository/default/swift/mona/LinkedList", nil, nil); r.Status != http.StatusMethodNotAllowed {
		t.Errorf("DELETE a package = %d, want 405", r.Status)
	}
}

func TestLoginChecksCredentialsAndNoURLMapsToAPackage(t *testing.T) {
	env := newHosted(t)
	if r := env.Do(t, http.MethodPost, "/repository/default/swift/login", nil, nil); r.Status != http.StatusOK {
		t.Errorf("login = %d %s", r.Status, r.Body)
	}
	env.Repository(t, meta.Repository{Name: "open", Format: Name, Type: meta.Hosted, AnonymousRead: true})
	env.User = ""
	if r := env.Do(t, http.MethodPost, "/repository/default/open/login", nil, nil); r.Status != http.StatusUnauthorized {
		t.Errorf("login with no credentials = %d, want 401", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/open/identifiers", nil, nil); r.Status != http.StatusBadRequest {
		t.Errorf("identifiers with no url = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/open/identifiers?url=https://github.com/mona/LinkedList", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("identifiers of a url = %d, want 404", r.Status)
	}
}

func TestAProxyAsksItsRemoteWithTheMediaTypesAndAGroupMergesItsMembers(t *testing.T) {
	asked := map[string]string{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked[r.URL.RequestURI()] = r.Header.Get("Accept")
		switch r.URL.RequestURI() {
		case "/mona/linkedlist":
			_, _ = w.Write([]byte(`{"releases": {"2.0.0": {}, "1.9.0": {"problem": {"status": 410}}}}`))
		case "/mona/linkedlist/2.0.0":
			_, _ = w.Write([]byte(`{"id": "mona.LinkedList", "version": "2.0.0"}`))
		case "/mona/linkedlist/2.0.0/Package.swift?swift-version=4.2":
			_, _ = w.Write([]byte(manifest4))
		case "/mona/linkedlist/2.0.0.zip":
			_, _ = w.Write([]byte("remote archive"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := newHosted(t)
	body, ct := formOf(t, zipOf(t, map[string]string{"Package.swift": manifest5}), "", nil, false)
	if r := publishRelease(t, env, "mona/LinkedList/1.0.0", body, ct); r.Status != http.StatusCreated {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	hosted, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "swift")
	if err != nil {
		t.Fatal(err)
	}
	proxy := env.Repository(t, meta.Repository{Name: "remote", Format: Name, Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "all", Name, hosted, proxy)
	base := "/repository/default/all/mona/LinkedList"
	if r := env.Do(t, http.MethodGet, base, nil, nil); r.Body != `{"releases":{"1.0.0":{},"2.0.0":{}}}`+"\n" || !strings.Contains(r.Header.Get("Link"), "/2.0.0>") {
		t.Errorf("the group's releases = %s %v, want the hosted one and the remote's available one", r.Body, r.Header)
	}
	if r := env.Do(t, http.MethodGet, base+"/2.0.0", nil, nil); !strings.Contains(r.Body, `"version":"2.0.0"`) {
		t.Errorf("a remote release = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, base+"/2.0.0/Package.swift?swift-version=4.2", nil, nil); r.Body != manifest4 {
		t.Errorf("a remote manifest for Swift 4.2 = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, base+"/2.0.0.zip", nil, nil); r.Body != "remote archive" {
		t.Errorf("a remote archive = %d %q", r.Status, r.Body)
	}
	for uri, want := range map[string]string{
		"/mona/linkedlist":       "application/vnd.swift.registry.v1+json",
		"/mona/linkedlist/2.0.0": "application/vnd.swift.registry.v1+json",
		"/mona/linkedlist/2.0.0/Package.swift?swift-version=4.2": "application/vnd.swift.registry.v1+swift",
		"/mona/linkedlist/2.0.0.zip":                             "application/vnd.swift.registry.v1+zip",
	} {
		if asked[uri] != want {
			t.Errorf("the remote was asked for %s with %q, want %q", uri, asked[uri], want)
		}
	}
}

func TestVersionsCompareByPrecedence(t *testing.T) {
	for _, c := range []struct {
		a, b string
		sign int
	}{{"1.10.0", "1.9.0", 1}, {"1.0.0", "1.0.0-beta", 1}, {"1.0.0-alpha", "1.0.0-beta", -1}, {"2.0.0+build", "2.0.0", 0}} {
		if got := compareVersions(c.a, c.b); (got > 0) != (c.sign > 0) || (got < 0) != (c.sign < 0) {
			t.Errorf("compareVersions(%s, %s) = %d, want the sign of %d", c.a, c.b, got, c.sign)
		}
	}
	if v := toolsVersion("// swift-tools-version: 5.9; experimentalFeatures\nimport X"); v != "5.9" {
		t.Errorf("toolsVersion = %q", v)
	}
}
