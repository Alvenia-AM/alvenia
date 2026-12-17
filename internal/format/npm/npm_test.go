// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestParseRequest(t *testing.T) {
	for p, want := range map[string]request{
		"lodash":                        {Package: "lodash"},
		"lodash/-/lodash-4.17.21.tgz":   {Package: "lodash", Tarball: "lodash-4.17.21.tgz"},
		"@types/node":                   {Package: "@types/node"},
		"@types/node/-/node-22.0.0.tgz": {Package: "@types/node", Tarball: "node-22.0.0.tgz"},
	} {
		if got, ok := parseRequest(p); !ok || got != want {
			t.Errorf("parseRequest(%s) = %+v, %v", p, got, ok)
		}
	}
	for _, bad := range []string{"Upper", "_private", ".hidden", "@/x", "@scope", "a/b", "lodash/-/x.zip", "lodash/-/a/b.tgz", "@s/n/extra"} {
		if _, ok := parseRequest(bad); ok {
			t.Errorf("parseRequest(%s) accepted", bad)
		}
	}
}

func TestOnlyPackumentsAreMutable(t *testing.T) {
	if !(Format{}).Mutable("@types/node") || (Format{}).Mutable("@types/node/-/node-22.0.0.tgz") {
		t.Error("a packument must be revalidated and a tarball never")
	}
}

// publishBody builds the body npm publish sends for one version.
func publishBody(
	name string,
	version string,
	content string,
) string {
	file := name[strings.LastIndex(name, "/")+1:] + "-" + version + ".tgz"
	body, _ := json.Marshal(map[string]any{
		"_id":       name,
		"name":      name,
		"dist-tags": map[string]string{"latest": version},
		"versions": map[string]any{version: map[string]any{
			"name": name, "version": version,
			"dist": map[string]string{"tarball": "http://localhost:4873/" + name + "/-/" + file, "shasum": "x"},
		}},
		"_attachments": map[string]any{name[:strings.LastIndex(name, "/")+1] + file: map[string]any{"content_type": "application/octet-stream", "data": base64.StdEncoding.EncodeToString([]byte(content))}},
	})
	return string(body)
}

type packument struct {
	DistTags map[string]string `json:"dist-tags"`
	Versions map[string]struct {
		Dist struct {
			Tarball string `json:"tarball"`
		} `json:"dist"`
	} `json:"versions"`
}

func getPackument(
	t *testing.T,
	env *coretest.Env,
	path string,
) packument {
	t.Helper()
	r := env.Do(t, http.MethodGet, path, nil, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, r.Status, r.Body)
	}
	var p packument
	if err := json.Unmarshal([]byte(r.Body), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAPublicationPastTheLimitIsAnswered413AndABrokenOne400(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "npm-small", Format: "npm", Type: meta.Hosted, MaxUploadBytes: 2048})
	put := func(body string) int {
		return env.Do(t, http.MethodPut, "/repository/default/npm-small/widget", strings.NewReader(body), nil).Status
	}
	if got := put(publishBody("widget", "1.0.0", strings.Repeat("x", 4096))); got != http.StatusRequestEntityTooLarge {
		t.Errorf("a publication of 5 KiB = %d, want 413", got)
	}
	if got := put("{not json"); got != http.StatusBadRequest {
		t.Errorf("a broken publication = %d, want 400", got)
	}
}

func TestPublishingVersions(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "npm-private", Format: "npm", Type: meta.Hosted})
	put := func(body string) int {
		return env.Do(t, http.MethodPut, "/repository/default/npm-private/@acme/widget", strings.NewReader(body), nil).Status
	}
	if got := put(publishBody("@acme/widget", "1.0.0", "tar 1")); got != http.StatusCreated {
		t.Fatalf("publish 1.0.0 = %d", got)
	}
	if got := put(publishBody("@acme/widget", "1.0.0", "other")); got != http.StatusForbidden {
		t.Errorf("publishing over 1.0.0 = %d, want 403", got)
	}
	if got := put(publishBody("@acme/widget", "1.1.0", "tar 2")); got != http.StatusCreated {
		t.Fatalf("publish 1.1.0 = %d", got)
	}
	if got := put(publishBody("@acme/other", "1.0.0", "x")); got != http.StatusBadRequest {
		t.Errorf("a publication naming another package = %d, want 400", got)
	}

	p := getPackument(t, env, "/repository/default/npm-private/@acme/widget")
	if len(p.Versions) != 2 || p.DistTags["latest"] != "1.1.0" {
		t.Errorf("packument = %+v, want both versions and latest 1.1.0", p)
	}
	tarball := p.Versions["1.0.0"].Dist.Tarball
	if tarball != env.URL+"/repository/default/npm-private/@acme/widget/-/widget-1.0.0.tgz" {
		t.Errorf("tarball URL = %s, want it on this repository", tarball)
	}
	if r := env.Do(t, http.MethodGet, strings.TrimPrefix(tarball, env.URL), nil, nil); r.Body != "tar 1" {
		t.Errorf("tarball 1.0.0 = %q", r.Body)
	}
}

func TestATarballNameCannotEscapeItsPackage(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "npm-private", Format: "npm", Type: meta.Hosted})
	body := strings.ReplaceAll(publishBody("widget", "1.0.0", "x"), "widget-1.0.0.tgz", "..")
	if r := env.Do(t, http.MethodPut, "/repository/default/npm-private/widget", strings.NewReader(body), nil); r.Status != http.StatusBadRequest {
		t.Errorf("tarball named .. = %d, want 400", r.Status)
	}
}

func TestInstallingThroughAProxyAndAGroup(t *testing.T) {
	var registry *httptest.Server
	registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-number":
			_, _ = w.Write([]byte(`{"name":"is-number","dist-tags":{"latest":"7.0.0"},"versions":{"7.0.0":{"name":"is-number","version":"7.0.0","dist":{"tarball":"` + registry.URL + `/is-number/-/is-number-7.0.0.tgz"}}}}`))
		case "/is-number/-/is-number-7.0.0.tgz":
			_, _ = w.Write([]byte("upstream tarball"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	env := coretest.New(t, Format{})
	proxy := env.Repository(t, meta.Repository{Name: "npmjs", Format: "npm", Type: meta.Proxy, RemoteURL: registry.URL})
	env.Group(t, "npm-all", "npm", proxy)

	p := getPackument(t, env, "/repository/default/npm-all/is-number")
	tarball := p.Versions["7.0.0"].Dist.Tarball
	if tarball != env.URL+"/repository/default/npm-all/is-number/-/is-number-7.0.0.tgz" {
		t.Errorf("tarball URL = %s, want it through the group", tarball)
	}
	if r := env.Do(t, http.MethodGet, strings.TrimPrefix(tarball, env.URL), nil, nil); r.Status != http.StatusOK || r.Body != "upstream tarball" {
		t.Errorf("tarball through the group = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/npmjs/is-number", strings.NewReader(publishBody("is-number", "8.0.0", "x")), nil); r.Status != http.StatusMethodNotAllowed {
		t.Errorf("publishing to a proxy = %d, want 405", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/npm-all/missing", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("unknown package = %d, want 404", r.Status)
	}
}

func TestAGroupMergesThePackumentsOfItsMembersTheFirstWinning(t *testing.T) {
	var registry *httptest.Server
	registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/is-number":
			tarball := registry.URL + "/is-number/-/is-number-"
			_, _ = w.Write([]byte(`{"name":"is-number","dist-tags":{"latest":"7.0.0","legacy":"6.0.0"},` +
				`"time":{"6.0.0":"2018-01-01T00:00:00.000Z","7.0.0":"2019-01-01T00:00:00.000Z"},"versions":{` +
				`"6.0.0":{"name":"is-number","version":"6.0.0","dist":{"tarball":"` + tarball + `6.0.0.tgz"}},` +
				`"7.0.0":{"name":"is-number","version":"7.0.0","dist":{"tarball":"` + tarball + `7.0.0.tgz"}}}}`))
		case "/is-number/-/is-number-7.0.0.tgz":
			_, _ = w.Write([]byte("upstream 7"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "npm-private", Format: "npm", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "npmjs", Format: "npm", Type: meta.Proxy, RemoteURL: registry.URL})
	env.Group(t, "npm-all", "npm", hosted, proxy)
	if r := env.Do(t, http.MethodPut, "/repository/default/npm-private/is-number", strings.NewReader(publishBody("is-number", "8.0.0", "ours 8")), nil); r.Status != http.StatusCreated {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	group := "/repository/default/npm-all/"
	read := func() (versions []string, tags map[string]string, times map[string]string) {
		var doc struct {
			Versions map[string]json.RawMessage `json:"versions"`
			DistTags map[string]string          `json:"dist-tags"`
			Time     map[string]string          `json:"time"`
		}
		r := env.Do(t, http.MethodGet, group+"is-number", nil, nil)
		if err := json.Unmarshal([]byte(r.Body), &doc); err != nil {
			t.Fatalf("group packument = %d %s", r.Status, r.Body)
		}
		for v := range doc.Versions {
			versions = append(versions, v)
		}
		slices.Sort(versions)
		return versions, doc.DistTags, doc.Time
	}
	versions, tags, times := read()
	if !slices.Equal(versions, []string{"6.0.0", "7.0.0", "8.0.0"}) || tags["latest"] != "8.0.0" || tags["legacy"] != "6.0.0" || times["7.0.0"] == "" || times["8.0.0"] == "" {
		t.Errorf("group packument: versions %v, dist-tags %v, time %v; want both members, the hosted latest first", versions, tags, times)
	}
	for file, want := range map[string]string{"is-number-8.0.0.tgz": "ours 8", "is-number-7.0.0.tgz": "upstream 7"} {
		if r := env.Do(t, http.MethodGet, group+"is-number/-/"+file, nil, nil); r.Status != http.StatusOK || r.Body != want {
			t.Errorf("%s through the group = %d %q, want %q", file, r.Status, r.Body, want)
		}
	}
	if r := env.Do(t, http.MethodGet, group+"-/package/is-number/dist-tags", nil, nil); strings.TrimSpace(r.Body) != `{"latest":"8.0.0","legacy":"6.0.0"}` {
		t.Errorf("group dist-tags = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodDelete, "/repository/default/npm-private/is-number/-rev/1", nil, nil); r.Status != http.StatusOK {
		t.Fatalf("unpublish = %d %s", r.Status, r.Body)
	}
	if versions, tags, _ = read(); !slices.Equal(versions, []string{"6.0.0", "7.0.0"}) || tags["latest"] != "7.0.0" {
		t.Errorf("after the hosted package is unpublished: versions %v, dist-tags %v; want the proxy's alone", versions, tags)
	}
}
