// SPDX-License-Identifier: EUPL-1.2

package conda

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// condaPackage builds a .conda package whose info tarball holds index, under infoName.
func condaPackage(
	t *testing.T,
	infoName string,
	index string,
) []byte {
	t.Helper()
	var info bytes.Buffer
	zw, err := zstd.NewWriter(&info)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: "info/index.json", Mode: 0o644, Size: int64(len(index)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte(index))
	_ = tw.Close()
	_ = zw.Close()
	var pkg bytes.Buffer
	z := zip.NewWriter(&pkg)
	for name, content := range map[string][]byte{"metadata.json": []byte(`{"conda_pkg_format_version": 2}`), infoName: info.Bytes()} {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write(content)
	}
	_ = z.Close()
	return pkg.Bytes()
}

// packages are the .tar.bz2 packages tar made for the tests: Go writes no bzip2.
//
//go:embed testdata/*.tar.bz2
var packages embed.FS

func testdata(
	t *testing.T,
	name string,
) []byte {
	t.Helper()
	b, err := packages.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha(
	b []byte,
) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// repodataOf fetches and parses <subdir>/repodata.json of the repository at address.
type repodataDoc struct {
	Info     map[string]string                     `json:"info"`
	Packages map[string]map[string]any             `json:"packages"`
	Conda    map[string]map[string]any             `json:"packages.conda"`
	Version  int                                   `json:"repodata_version"`
	Removed  []string                              `json:"removed"`
	Other    map[string]map[string]json.RawMessage `json:"-"`
}

func repodataOf(
	t *testing.T,
	env *coretest.Env,
	address string,
	subdir string,
) repodataDoc {
	t.Helper()
	r := env.Do(t, http.MethodGet, address+subdir+"/repodata.json", nil, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET repodata = %d %s", r.Status, r.Body)
	}
	var doc repodataDoc
	if err := json.Unmarshal([]byte(r.Body), &doc); err != nil {
		t.Fatalf("repodata %s: %v", r.Body, err)
	}
	return doc
}

const toolIndex = `{"name":"tool","version":"2.0","build":"h1_0","build_number":0,"subdir":"linux-64","depends":["python >=3.12"]}`

func TestOnlyTheIndexesAreMutable(t *testing.T) {
	f := Format{}
	for _, p := range []string{"noarch/repodata.json", "linux-64/repodata.json.zst", "channeldata.json"} {
		if !f.Mutable(p) {
			t.Errorf("%s must be revalidated", p)
		}
	}
	if f.Mutable("noarch/hello-1.0.0-0.tar.bz2") {
		t.Error("a package must never be revalidated")
	}
}

func TestUploadedPackagesAreListedInTheirSubdirRepodata(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "conda", Format: "conda", Type: meta.Hosted})
	address := "/repository/default/conda/"
	bz2 := testdata(t, "hello-1.0.0-0.tar.bz2")
	tool := condaPackage(t, "info-tool-2.0-h1_0.tar.zst", toolIndex)
	for p, body := range map[string][]byte{"noarch/hello-1.0.0-0.tar.bz2": bz2, "linux-64/tool-2.0-h1_0.conda": tool} {
		if r := env.Do(t, http.MethodPut, address+p, bytes.NewReader(body), nil); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", p, r.Status, r.Body)
		}
	}
	noarch := repodataOf(t, env, address, "noarch")
	hello := noarch.Packages["hello-1.0.0-0.tar.bz2"]
	if noarch.Info["subdir"] != "noarch" || noarch.Version != 1 || len(noarch.Conda) != 0 || hello["name"] != "hello" || hello["sha256"] != sha(bz2) || hello["size"] != float64(len(bz2)) {
		t.Errorf("noarch repodata = %+v, want hello with its sha256 and size", noarch)
	}
	linux := repodataOf(t, env, address, "linux-64")
	if entry := linux.Conda["tool-2.0-h1_0.conda"]; len(linux.Packages) != 0 || entry["sha256"] != sha(tool) || entry["depends"] == nil {
		t.Errorf("linux-64 repodata = %+v, want tool under packages.conda", linux)
	}
	for _, p := range []string{"noarch/repodata.json.zst", "noarch/current_repodata.json", "Bad/repodata.json"} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 so conda reads repodata.json", p, r.Status)
		}
	}
	if r := env.Do(t, http.MethodHead, address+"noarch/repodata.json", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD repodata = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"noarch/hello-1.0.0-0.tar.bz2", nil, nil); r.Body != string(bz2) {
		t.Errorf("GET the package = %d", r.Status)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewPackageAtItsName(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "conda", Format: "conda", Type: meta.Hosted})
	put := func(p string, body []byte) coretest.Response {
		return env.Do(t, http.MethodPut, "/repository/default/conda/"+p, bytes.NewReader(body), nil)
	}
	bz2 := testdata(t, "hello-1.0.0-0.tar.bz2")
	if r := put("noarch/hello-1.0.0-0.tar.bz2", bz2); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":           {"noarch/hello-1.0.0-0.tar.bz2", bz2, "already exists"},
		"other subdir":    {"linux-64/hello-1.0.0-0.tar.bz2", bz2, "for subdir noarch, not linux-64"},
		"index no subdir": {"linux-64/tool-2.0-h1_0.conda", condaPackage(t, "info-tool.tar.zst", `{"name":"tool","version":"2.0","build":"h1_0"}`), "names no subdir"},
		"other name":      {"noarch/hello-1.0.1-0.tar.bz2", bz2, "names hello-1.0.0-0"},
		"two extensions":  {"noarch/hello-1.0.0-0.conda.tar.bz2", bz2, "not hello-1.0.0-0.conda"},
		"a wheel":         {"noarch/hello-1.0.0-0.whl", bz2, "<subdir>/<name>-<version>-<build>"},
		"no subdir":       {"hello-1.0.0-0.tar.bz2", bz2, "<subdir>/<name>-<version>-<build>"},
		"no index.json":   {"noarch/empty-1.0.0-0.tar.bz2", testdata(t, "empty-1.0.0-0.tar.bz2"), "no info/index.json"},
		"not a zip":       {"linux-64/tool-2.0-h1_0.conda", bz2, "not a .conda package"},
		"no info tar":     {"linux-64/tool-2.0-h1_0.conda", condaPackage(t, "pkg-tool.tar.zst", toolIndex), "no info-*.tar.zst"},
		"not zstd":        {"linux-64/tool-2.0-h1_0.conda", zipOf(t, "info-tool.tar.zst", "plain"), "magic number mismatch"},
		"index not JSON":  {"linux-64/tool-2.0-h1_0.conda", condaPackage(t, "info-tool.tar.zst", "not json"), "read the info/index.json"},
	} {
		if r := put(c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

func zipOf(
	t *testing.T,
	name string,
	content string,
) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte(content))
	_ = z.Close()
	return b.Bytes()
}

// remoteChannel serves a noarch repodata.json; body is its content.
func remoteChannel(
	t *testing.T,
	body string,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/noarch/repodata.json":
			_, _ = w.Write([]byte(body))
		case "/noarch/repodata.json.zst":
			_, _ = w.Write([]byte("compressed"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const remoteRepodata = `{"info":{"subdir":"noarch"},"packages":{"hello-1.0.0-0.tar.bz2":{"name":"hello","license":"theirs"},` +
	`"praise-1.0-0.tar.bz2":{"name":"praise","depends":["python"]}},"removed":["old-1.0-0.tar.bz2"],` +
	`"packages.conda":{"six-1.16-0.conda":{"name":"six","nested":{"a":[1,{"b":2}]}}},"repodata_version":1}`

func TestAProxyPassesItsRemoteRepodataOnAsItIs(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := remoteChannel(t, remoteRepodata)
	env.Repository(t, meta.Repository{Name: "forge", Format: "conda", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	for p, want := range map[string]string{"noarch/repodata.json": remoteRepodata, "noarch/repodata.json.zst": "compressed"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/forge/"+p, nil, nil); r.Body != want {
			t.Errorf("GET %s = %d %q, want the remote's", p, r.Status, r.Body)
		}
	}
}

func TestAGroupStreamsItsChannelsIntoOneRepodata(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := remoteChannel(t, remoteRepodata)
	hosted := env.Repository(t, meta.Repository{Name: "conda", Format: "conda", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "forge", Format: "conda", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "conda-all", "conda", hosted, proxy)
	if r := env.Do(t, http.MethodPut, "/repository/default/conda/noarch/hello-1.0.0-0.tar.bz2", bytes.NewReader(testdata(t, "hello-1.0.0-0.tar.bz2")), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	doc := repodataOf(t, env, "/repository/default/conda-all/", "noarch")
	if len(doc.Packages) != 2 || doc.Packages["hello-1.0.0-0.tar.bz2"]["license"] != "EUPL-1.2" || doc.Packages["praise-1.0-0.tar.bz2"] == nil {
		t.Errorf("packages = %v, want the hosted hello, first, and the remote praise", doc.Packages)
	}
	if six := doc.Conda["six-1.16-0.conda"]; six == nil || six["nested"] == nil {
		t.Errorf("packages.conda = %v, want the remote six whole", doc.Conda)
	}
}

func TestAGroupSkipsADeadChannelAndEndsShortOnABrokenOne(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "conda", Format: "conda", Type: meta.Hosted})
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(dead.Close)
	deadProxy := env.Repository(t, meta.Repository{Name: "dead", Format: "conda", Type: meta.Proxy, RemoteURL: dead.URL, MetadataMaxAge: 3600e9})
	broken := env.Repository(t, meta.Repository{Name: "broken", Format: "conda", Type: meta.Proxy, RemoteURL: remoteChannel(t, `["not","an","object"]`).URL, MetadataMaxAge: 3600e9})
	if r := env.Do(t, http.MethodPut, "/repository/default/conda/noarch/hello-1.0.0-0.tar.bz2", bytes.NewReader(testdata(t, "hello-1.0.0-0.tar.bz2")), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	env.Group(t, "with-dead", "conda", deadProxy, hosted)
	if doc := repodataOf(t, env, "/repository/default/with-dead/", "noarch"); doc.Packages["hello-1.0.0-0.tar.bz2"] == nil {
		t.Errorf("repodata with a dead channel = %v, want the hosted package", doc.Packages)
	}
	env.Group(t, "with-broken", "conda", hosted, broken)
	req, err := http.NewRequest(http.MethodGet, env.URL+"/repository/default/with-broken/noarch/repodata.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(env.User, env.Password)
	// The connection is cut, before the headers or while the body streams, never ended as if whole.
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if body, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("repodata with a broken channel = %s, want the connection cut rather than an index missing that channel", body)
	}
}

func TestEntriesOfRefusesWhatIsNotARepodata(t *testing.T) {
	for name, body := range map[string]string{
		"an array":         `[1]`,
		"packages no map":  `{"packages":[1]}`,
		"cut short":        `{"packages":{"a":{"name":`,
		"cut in a skip":    `{"info":{"subdir":`,
		"not json":         `{"packages" 1}`,
		"cut after a name": `{"packages":{"a"`,
	} {
		if err := entriesOf(strings.NewReader(body), "packages", func(string, json.RawMessage) error { return nil }); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestACorruptRecordFailsTheRepodata(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "conda", Format: "conda", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: "noarch/hello-1.0.0-0.tar.bz2", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/octet-stream", Attributes: []byte(`null`)}); err != nil {
		t.Fatal(err)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/conda/noarch/repodata.json", nil, nil); r.Status != http.StatusInternalServerError {
		t.Errorf("GET repodata = %d, want 500", r.Status)
	}
}
