// SPDX-License-Identifier: EUPL-1.2

package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// tarball builds a chart archive holding files, keyed by their path in the archive.
func tarball(
	t *testing.T,
	files map[string]string,
) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// chartArchive is the archive helm package makes of a chart name at version.
func chartArchive(
	t *testing.T,
	name string,
	version string,
) []byte {
	t.Helper()
	return tarball(t, map[string]string{
		name + "/Chart.yaml":            "apiVersion: v2\nname: " + name + "\nversion: " + version + "\ndescription: A chart\nappVersion: \"2.0\"\n",
		name + "/values.yaml":           "replicas: 1\n",
		name + "/charts/sub/Chart.yaml": "apiVersion: v2\nname: sub\nversion: 9.9.9\n",
	})
}

func sha(
	b []byte,
) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// readIndex fetches and parses the index.yaml of the repository at address.
func readIndex(
	t *testing.T,
	env *coretest.Env,
	address string,
) index {
	t.Helper()
	resp := env.Do(t, http.MethodGet, address+"index.yaml", nil, nil)
	if resp.Status != http.StatusOK {
		t.Fatalf("GET index.yaml = %d %s", resp.Status, resp.Body)
	}
	var idx index
	if err := yaml.Unmarshal([]byte(resp.Body), &idx); err != nil {
		t.Fatalf("index.yaml: %v\n%s", err, resp.Body)
	}
	return idx
}

func versions(
	idx index,
	name string,
) []string {
	var out []string
	for _, e := range idx.Entries[name] {
		v, _ := e["version"].(string)
		out = append(out, v)
	}
	return out
}

func TestReadChartTakesTheTopChartYAML(t *testing.T) {
	c, err := readChart(bytes.NewReader(chartArchive(t, "web", "1.2.3")))
	if err != nil || c.name != "web" || c.version != "1.2.3" || c.file() != "web-1.2.3.tgz" || c.metadata["appVersion"] != "2.0" {
		t.Fatalf("readChart = %+v, %v; want web 1.2.3 with its metadata, not the subchart's", c, err)
	}
}

func TestReadChartRefusesWhatIsNotAChart(t *testing.T) {
	cases := map[string][]byte{
		"not gzip":         []byte("plain"),
		"no Chart.yaml":    tarball(t, map[string]string{"web/values.yaml": "a: 1\n"}),
		"bad YAML":         tarball(t, map[string]string{"web/Chart.yaml": "name: [\n"}),
		"uppercase name":   tarball(t, map[string]string{"web/Chart.yaml": "name: Web\nversion: 1.0.0\n"}),
		"no version":       tarball(t, map[string]string{"web/Chart.yaml": "name: web\n"}),
		"bad version":      tarball(t, map[string]string{"web/Chart.yaml": "name: web\nversion: latest\n"}),
		"huge Chart.yaml":  tarball(t, map[string]string{"web/Chart.yaml": "name: web\nversion: 1.0.0\ndescription: " + strings.Repeat("x", archive.MaxFile) + "\n"}),
		"truncated gzip":   chartArchive(t, "web", "1.0.0")[:20],
		"Chart.yaml alone": tarball(t, map[string]string{"Chart.yaml": "name: web\nversion: 1.0.0\n"}),
	}
	for name, b := range cases {
		if c, err := readChart(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: read as %+v, want an error", name, c)
		}
	}
}

func TestAnArchiveCutInsideItsChartYAMLIsRefused(t *testing.T) {
	// Random bytes do not compress, so cutting the archive in half cuts the Chart.yaml after its header.
	noise := make([]byte, 64<<10)
	_, _ = rand.Read(noise)
	whole := tarball(t, map[string]string{"web/Chart.yaml": "name: web\nversion: 1.0.0\ndescription: " + hex.EncodeToString(noise) + "\n"})
	if c, err := readChart(bytes.NewReader(whole[:len(whole)/2])); err == nil || !strings.Contains(err.Error(), "read Chart.yaml") {
		t.Errorf("readChart of a cut archive = %+v, %v; want an error reading the Chart.yaml", c, err)
	}
}

func TestOnlyTheIndexIsMutable(t *testing.T) {
	if !(Format{}).Mutable("index.yaml") || (Format{}).Mutable("web-1.0.0.tgz") {
		t.Error("the index must be revalidated and a chart never")
	}
}

func TestAnUploadedChartIsListedServedAndForgottenOnceDeleted(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "charts", Format: "helm", Type: meta.Hosted})
	address := "/repository/default/charts/"
	chart := chartArchive(t, "web", "1.2.3")
	if resp := env.Do(t, http.MethodPut, address+"web-1.2.3.tgz", bytes.NewReader(chart), nil); resp.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", resp.Status, resp.Body)
	}
	if resp := env.Do(t, http.MethodPut, address+"web-1.2.3.tgz", bytes.NewReader(chart), nil); resp.Status != http.StatusBadRequest || !strings.Contains(resp.Body, "already exists") {
		t.Errorf("PUT again = %d %s, want 400: a version never changes", resp.Status, resp.Body)
	}
	idx := readIndex(t, env, address)
	entries := idx.Entries["web"]
	if idx.APIVersion != "v1" || len(entries) != 1 {
		t.Fatalf("index = %+v, want web once", idx)
	}
	e := entries[0]
	urls, _ := e["urls"].([]any)
	if e["version"] != "1.2.3" || e["appVersion"] != "2.0" || e["digest"] != sha(chart) || len(urls) != 1 || urls[0] != "web-1.2.3.tgz" || e["created"] == nil {
		t.Errorf("entry = %v, want the Chart.yaml with its link, digest and date", e)
	}
	if resp := env.Do(t, http.MethodHead, address+"index.yaml", nil, nil); resp.Status != http.StatusOK || resp.Body != "" {
		t.Errorf("HEAD index.yaml = %d %q", resp.Status, resp.Body)
	}
	if resp := env.Do(t, http.MethodGet, address+"web-1.2.3.tgz", nil, nil); resp.Status != http.StatusOK || resp.Body != string(chart) {
		t.Errorf("GET chart = %d, %d bytes; want the archive", resp.Status, len(resp.Body))
	}
	if resp := env.Do(t, http.MethodDelete, address+"web-1.2.3.tgz", nil, nil); resp.Status != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", resp.Status, resp.Body)
	}
	if got := readIndex(t, env, address); len(got.Entries) != 0 {
		t.Errorf("index after the delete = %v, want no chart left", got.Entries)
	}
}

func TestAnUploadIsRefusedUnlessItIsAChartAtItsName(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "charts", Format: "helm", Type: meta.Hosted})
	address := "/repository/default/charts/"
	cases := map[string]struct {
		path string
		body []byte
		want string
	}{
		"not a chart":   {"web-1.0.0.tgz", []byte("plain"), "not a gzipped archive"},
		"another name":  {"other-1.0.0.tgz", chartArchive(t, "web", "1.0.0"), "goes to web-1.0.0.tgz"},
		"the index":     {"index.yaml", chartArchive(t, "web", "1.0.0"), "goes to web-1.0.0.tgz"},
		"invalid Chart": {"web-1.0.0.tgz", tarball(t, map[string]string{"web/Chart.yaml": "name: web\nversion: x\n"}), "invalid chart version"},
		"not JSON":      {"web-1.0.0.tgz", tarball(t, map[string]string{"web/Chart.yaml": "name: web\nversion: 1.0.0\nweight: .nan\n"}), "Chart.yaml"},
	}
	for name, c := range cases {
		resp := env.Do(t, http.MethodPut, address+c.path, bytes.NewReader(c.body), nil)
		if resp.Status != http.StatusBadRequest || !strings.Contains(resp.Body, c.want) {
			t.Errorf("%s: PUT = %d %s, want 400 with %q", name, resp.Status, resp.Body, c.want)
		}
	}
	if got := readIndex(t, env, address); len(got.Entries) != 0 {
		t.Errorf("index = %v, want nothing from refused uploads", got.Entries)
	}
}

func TestTheIndexSkipsAnAssetThatSaysNothing(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "charts", Format: "helm", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: "notes.txt", Blob: blob.Info{Digest: blob.Digest(sha([]byte("x"))), Size: 1}, ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	if got := readIndex(t, env, "/repository/default/charts/"); len(got.Entries) != 0 {
		t.Errorf("index = %v, want nothing", got.Entries)
	}
}

func TestACorruptRecordFailsTheIndexRatherThanServingAWrongOne(t *testing.T) {
	env := coretest.New(t, Format{})
	for i, attributes := range []string{`[1]`, `null`} {
		name := "charts" + strconv.Itoa(i)
		repo := env.Repository(t, meta.Repository{Name: name, Format: "helm", Type: meta.Hosted})
		if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: "web-1.0.0.tgz", Blob: blob.Info{Digest: blob.Digest(sha([]byte("x"))), Size: 1}, ContentType: "application/gzip", Attributes: []byte(attributes)}); err != nil {
			t.Fatal(err)
		}
		if resp := env.Do(t, http.MethodGet, "/repository/default/"+name+"/index.yaml", nil, nil); resp.Status != http.StatusInternalServerError {
			t.Errorf("GET the index of a chart whose attributes are %s = %d %s, want 500", attributes, resp.Status, resp.Body)
		}
	}
}

// remoteRepo serves a chart repository whose index links one chart relatively, one under its own address and
// one on another host.
func remoteRepo(
	t *testing.T,
	charts map[string][]byte,
	failing *bool,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if *failing {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/stable/index.yaml" {
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n" +
				"  web:\n  - name: web\n    version: 1.2.3\n    urls: [charts/web-1.2.3.tgz]\n  - name: web\n    version: 0.9.0\n    urls: [" + srv.URL + "/stable/charts/web-0.9.0.tgz]\n" +
				"  db:\n  - name: db\n    version: 5.0.0\n    urls: [https://elsewhere.example/db-5.0.0.tgz]\n"))
			return
		}
		if b, ok := charts[strings.TrimPrefix(r.URL.Path, "/stable/")]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyLinksTheRemoteChartsToItself(t *testing.T) {
	env := coretest.New(t, Format{})
	chart := chartArchive(t, "web", "0.9.0")
	failing := false
	remote := remoteRepo(t, map[string][]byte{"charts/web-0.9.0.tgz": chart}, &failing)
	env.Repository(t, meta.Repository{Name: "stable", Format: "helm", Type: meta.Proxy, RemoteURL: remote.URL + "/stable", MetadataMaxAge: 3600e9})
	address := "/repository/default/stable/"
	idx := readIndex(t, env, address)
	links := map[string]any{}
	for _, name := range []string{"web", "db"} {
		for _, e := range idx.Entries[name] {
			links[e["version"].(string)] = e["urls"].([]any)[0]
		}
	}
	want := map[string]any{"1.2.3": "charts/web-1.2.3.tgz", "0.9.0": "charts/web-0.9.0.tgz", "5.0.0": "https://elsewhere.example/db-5.0.0.tgz"}
	for version, link := range want {
		if links[version] != link {
			t.Errorf("link of %s = %v, want %v", version, links[version], link)
		}
	}
	if resp := env.Do(t, http.MethodGet, address+"charts/web-0.9.0.tgz", nil, nil); resp.Status != http.StatusOK || resp.Body != string(chart) {
		t.Errorf("GET through the proxy = %d, want the remote chart", resp.Status)
	}
}

func TestAGroupMergesItsIndexesFirstMemberWinning(t *testing.T) {
	env := coretest.New(t, Format{})
	failing := false
	remote := remoteRepo(t, nil, &failing)
	hosted := env.Repository(t, meta.Repository{Name: "charts", Format: "helm", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "stable", Format: "helm", Type: meta.Proxy, RemoteURL: remote.URL + "/stable", MetadataMaxAge: 1})
	env.Group(t, "all", "helm", hosted, proxy)
	ours := chartArchive(t, "web", "1.2.3")
	if resp := env.Do(t, http.MethodPut, "/repository/default/charts/web-1.2.3.tgz", bytes.NewReader(ours), nil); resp.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", resp.Status, resp.Body)
	}
	idx := readIndex(t, env, "/repository/default/all/")
	if got := versions(idx, "web"); len(got) != 2 || got[0] != "1.2.3" || got[1] != "0.9.0" {
		t.Errorf("web versions = %v, want the hosted 1.2.3 then the remote 0.9.0", got)
	}
	if idx.Entries["web"][0]["digest"] != sha(ours) {
		t.Errorf("web 1.2.3 = %v, want the hosted one, listed first", idx.Entries["web"][0])
	}
	if got := versions(idx, "db"); len(got) != 1 {
		t.Errorf("db versions = %v, want the remote one", got)
	}

	// A failing member leaves the others answering; with none answering, the failure shows.
	down := true
	dead := env.Repository(t, meta.Repository{Name: "dead", Format: "helm", Type: meta.Proxy, RemoteURL: remoteRepo(t, nil, &down).URL + "/stable", MetadataMaxAge: 1})
	env.Group(t, "some", "helm", dead, hosted)
	if got := versions(readIndex(t, env, "/repository/default/some/"), "web"); len(got) != 1 {
		t.Errorf("web versions with a remote down and never cached = %v, want the hosted one", got)
	}
	env.Group(t, "none", "helm", dead)
	if resp := env.Do(t, http.MethodGet, "/repository/default/none/index.yaml", nil, nil); resp.Status != http.StatusBadGateway {
		t.Errorf("GET index.yaml of a group whose only member fails = %d, want 502", resp.Status)
	}
}

func TestAProxyRefusesAnIndexThatIsNotYAML(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("entries: [unclosed\n"))
	}))
	t.Cleanup(remote.Close)
	env.Repository(t, meta.Repository{Name: "broken", Format: "helm", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	if resp := env.Do(t, http.MethodGet, "/repository/default/broken/index.yaml", nil, nil); resp.Status != http.StatusBadGateway {
		t.Errorf("GET index.yaml = %d, want 502 for a remote index that does not parse", resp.Status)
	}
}

func TestAProxySkipsTheEmptyEntriesOfItsRemoteIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  web:\n  - null\n  - name: web\n    version: 1.0.0\n    urls: [web-1.0.0.tgz]\n"))
	}))
	t.Cleanup(remote.Close)
	env.Repository(t, meta.Repository{Name: "odd", Format: "helm", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	if got := versions(readIndex(t, env, "/repository/default/odd/"), "web"); len(got) != 1 || got[0] != "1.0.0" {
		t.Errorf("web versions = %v, want 1.0.0 alone", got)
	}
}

func TestAProxyRefusesAnIndexPastItsLimit(t *testing.T) {
	env := coretest.New(t, Format{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("apiVersion: v1\n# " + strings.Repeat("x", maxRemoteIndex) + "\n"))
	}))
	t.Cleanup(remote.Close)
	env.Repository(t, meta.Repository{Name: "huge", Format: "helm", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	if resp := env.Do(t, http.MethodGet, "/repository/default/huge/index.yaml", nil, nil); resp.Status != http.StatusBadGateway {
		t.Errorf("GET an index past 64 MiB = %d, want 502", resp.Status)
	}
}

func TestOnlyARegularChartYAMLCounts(t *testing.T) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "web/Chart.yaml", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	_ = tw.Close()
	_ = gz.Close()
	if c, err := readChart(bytes.NewReader(b.Bytes())); err == nil {
		t.Errorf("a Chart.yaml symlink was read as %+v", c)
	}
}

func TestLocalURLsLeavesWhatIsNotAListOfLinks(t *testing.T) {
	if got := localURLs("x", "https://r/"); got != "x" {
		t.Errorf("localURLs of a string = %v", got)
	}
	got := localURLs([]any{"https://r/a.tgz", "https://r/", 7}, "https://r/").([]any)
	if got[0] != "a.tgz" || got[1] != "https://r/" || got[2] != 7 {
		t.Errorf("localURLs = %v, want a.tgz, the bare base and 7 untouched", got)
	}
}
