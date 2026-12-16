// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const widget = "/repository/default/npm-private/@acme/widget"

func hostedWidget(
	t *testing.T,
	versions ...string,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "npm-private", Format: "npm", Type: meta.Hosted})
	for _, v := range versions {
		if r := env.Do(t, http.MethodPut, widget, strings.NewReader(publishBody("@acme/widget", v, "tar "+v)), nil); r.Status != http.StatusCreated {
			t.Fatalf("publish %s = %d %s", v, r.Status, r.Body)
		}
	}
	return env
}

// sendBack sends the packument back as npm deprecate and npm unpublish do, with the versions kept and changed.
func sendBack(
	t *testing.T,
	env *coretest.Env,
	path string,
	method string,
	versions map[string]any,
) coretest.Response {
	t.Helper()
	body, err := json.Marshal(map[string]any{"_id": "@acme/widget", "name": "@acme/widget", "versions": versions})
	if err != nil {
		t.Fatal(err)
	}
	return env.Do(t, method, path, strings.NewReader(string(body)), nil)
}

func TestPublicationsSentAtOnceKeepEveryVersion(t *testing.T) {
	env := hostedWidget(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			v := "1." + strconv.Itoa(i) + ".0"
			if r := env.Do(t, http.MethodPut, widget, strings.NewReader(publishBody("@acme/widget", v, "tar "+v)), nil); r.Status != http.StatusCreated {
				t.Errorf("publish %s = %d %s", v, r.Status, r.Body)
			}
		})
	}
	wg.Wait()
	if p := getPackument(t, env, widget); len(p.Versions) != 8 {
		t.Errorf("packument lists %d versions, want the 8 published at once", len(p.Versions))
	}
}

func TestDistTagsPointAtPublishedVersionsAndLatestStays(t *testing.T) {
	env := hostedWidget(t, "1.0.0", "1.1.0")
	tags := "/repository/default/npm-private/-/package/@acme%2fwidget/dist-tags"
	put := func(tag, body string) int {
		return env.Do(t, http.MethodPut, tags+"/"+tag, strings.NewReader(body), nil).Status
	}
	if got := put("beta", `"1.0.0"`); got != http.StatusOK {
		t.Fatalf("dist-tag add beta = %d", got)
	}
	if got := put("next", `"9.9.9"`); got != http.StatusNotFound {
		t.Errorf("a tag on an unpublished version = %d, want 404", got)
	}
	if got := put("1.2.0", `"1.0.0"`); got != http.StatusBadRequest {
		t.Errorf("a tag reading as a version = %d, want 400", got)
	}
	if r := env.Do(t, http.MethodDelete, tags+"/latest", nil, nil); r.Status != http.StatusBadRequest {
		t.Errorf("removing latest = %d, want 400", r.Status)
	}
	r := env.Do(t, http.MethodGet, tags, nil, nil)
	var listed map[string]string
	if err := json.Unmarshal([]byte(r.Body), &listed); err != nil || listed["beta"] != "1.0.0" || listed["latest"] != "1.1.0" {
		t.Errorf("dist-tag ls = %s, %v", r.Body, err)
	}
	if r := env.Do(t, http.MethodDelete, tags+"/beta", nil, nil); r.Status != http.StatusOK {
		t.Errorf("dist-tag rm beta = %d", r.Status)
	}
	if p := getPackument(t, env, widget); len(p.DistTags) != 1 {
		t.Errorf("dist-tags after rm = %v, want latest only", p.DistTags)
	}
}

func TestADeprecationChangesTheMessageAndNothingElseOfAVersion(t *testing.T) {
	env := hostedWidget(t, "1.0.0")
	deprecated := map[string]any{"1.0.0": map[string]any{"name": "@acme/widget", "version": "1.0.0", "deprecated": "use 2.0.0",
		"dist": map[string]string{"tarball": "http://elsewhere.example/evil.tgz"}}}
	if r := sendBack(t, env, widget, http.MethodPut, deprecated); r.Status != http.StatusOK {
		t.Fatalf("deprecate = %d %s", r.Status, r.Body)
	}
	var doc struct {
		Versions map[string]struct {
			Deprecated *string `json:"deprecated"`
			Dist       struct {
				Tarball string `json:"tarball"`
			} `json:"dist"`
		} `json:"versions"`
	}
	read := func() {
		t.Helper()
		if err := json.Unmarshal([]byte(env.Do(t, http.MethodGet, widget, nil, nil).Body), &doc); err != nil {
			t.Fatal(err)
		}
	}
	read()
	v := doc.Versions["1.0.0"]
	if v.Deprecated == nil || *v.Deprecated != "use 2.0.0" || !strings.HasSuffix(v.Dist.Tarball, "/npm-private/@acme/widget/-/widget-1.0.0.tgz") {
		t.Errorf("deprecated version = %+v, want the message and its own tarball", v)
	}
	undeprecated := map[string]any{"1.0.0": map[string]any{"name": "@acme/widget", "version": "1.0.0", "deprecated": ""}}
	if r := sendBack(t, env, widget, http.MethodPut, undeprecated); r.Status != http.StatusOK {
		t.Fatalf("undeprecate = %d", r.Status)
	}
	read()
	if doc.Versions["1.0.0"].Deprecated != nil {
		t.Errorf("an undeprecated version keeps %q", *doc.Versions["1.0.0"].Deprecated)
	}
	if r := sendBack(t, env, widget, http.MethodPut, map[string]any{"1.0.0": map[string]any{}, "2.0.0": map[string]any{}}); r.Status != http.StatusBadRequest {
		t.Errorf("a version sent back without its tarball = %d, want 400", r.Status)
	}
}

func TestUnpublishingAVersionThenThePackageNeverFreesAVersion(t *testing.T) {
	env := hostedWidget(t, "1.0.0", "1.1.0")
	kept := map[string]any{"1.0.0": map[string]any{"name": "@acme/widget", "version": "1.0.0"}}
	if r := sendBack(t, env, widget+"/-rev/undefined", http.MethodPut, kept); r.Status != http.StatusOK {
		t.Fatalf("unpublish 1.1.0 = %d %s", r.Status, r.Body)
	}
	p := getPackument(t, env, widget)
	if len(p.Versions) != 1 || p.DistTags["latest"] != "1.0.0" {
		t.Errorf("packument after unpublishing 1.1.0 = %+v, want 1.0.0 as latest", p)
	}
	tarballs := widget + "/-/widget-"
	if r := env.Do(t, http.MethodGet, tarballs+"1.1.0.tgz", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("tarball of the unpublished version = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodDelete, tarballs+"1.1.0.tgz/-rev/undefined", nil, nil); r.Status != http.StatusOK {
		t.Errorf("npm deleting the tarball afterwards = %d, want 200", r.Status)
	}
	if r := env.Do(t, http.MethodDelete, tarballs+"1.0.0.tgz/-rev/undefined", nil, nil); r.Status != http.StatusConflict {
		t.Errorf("deleting a published version's tarball = %d, want 409", r.Status)
	}
	publish := func(v string) int {
		return env.Do(t, http.MethodPut, widget, strings.NewReader(publishBody("@acme/widget", v, "new "+v)), nil).Status
	}
	if got := publish("1.1.0"); got != http.StatusForbidden {
		t.Errorf("republishing the unpublished 1.1.0 = %d, want 403", got)
	}
	if r := env.Do(t, http.MethodDelete, widget+"/-rev/undefined", nil, nil); r.Status != http.StatusOK {
		t.Fatalf("unpublish the package = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, widget, nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an unpublished package = %d, want 404", r.Status)
	}
	if got := publish("1.0.0"); got != http.StatusForbidden {
		t.Errorf("republishing 1.0.0 of the unpublished package = %d, want 403", got)
	}
	if got := publish("2.0.0"); got != http.StatusCreated {
		t.Errorf("a new version after the unpublication = %d, want 201", got)
	}
	if p := getPackument(t, env, widget); len(p.Versions) != 1 || p.DistTags["latest"] != "2.0.0" {
		t.Errorf("packument after a new version = %+v", p)
	}
}

func TestAnAuditGoesToTheRemoteOfAProxyAndAHostedRepositoryKnowsNone(t *testing.T) {
	var sent string
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/"+auditPath {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		sent = string(b) + " " + r.Header.Get("Content-Encoding")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"lodash":[{"id":1523,"severity":"high"}]}`))
	}))
	t.Cleanup(registry.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "npm-private", Format: "npm", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "npmjs", Format: "npm", Type: meta.Proxy, RemoteURL: registry.URL})
	env.Group(t, "npm-all", "npm", hosted, proxy)
	header := http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"identity"}}
	r := env.Do(t, http.MethodPost, "/repository/default/npm-all/"+auditPath, strings.NewReader(`{"lodash":["4.17.20"]}`), header)
	if r.Status != http.StatusOK || !strings.Contains(r.Body, `"severity":"high"`) || sent != `{"lodash":["4.17.20"]} identity` {
		t.Errorf("audit through the group = %d %s, remote got %q", r.Status, r.Body, sent)
	}
	if r := env.Do(t, http.MethodPost, "/repository/default/npm-private/"+auditPath, strings.NewReader(`{}`), header); r.Status != http.StatusOK || r.Body != "{}" {
		t.Errorf("audit of a hosted repository = %d %s, want no advisory", r.Status, r.Body)
	}
	read := httptest.NewRequest(http.MethodPost, "/"+auditPath, nil)
	if !(Format{}).Reads(read) || (Format{}).Reads(httptest.NewRequest(http.MethodPut, "/widget", nil)) {
		t.Error("an audit must need read permission only, and a publication write")
	}
}

func TestParseRevisionsAndDistTags(t *testing.T) {
	for p, want := range map[string]request{
		"@acme/widget/-rev/3-abc":                   {Package: "@acme/widget", Rev: true},
		"@acme/widget/-/widget-1.0.0.tgz/-rev/3-ab": {Package: "@acme/widget", Tarball: "widget-1.0.0.tgz", Rev: true},
	} {
		if got, ok := parseRequest(p); !ok || got != want {
			t.Errorf("parseRequest(%s) = %+v, %v", p, got, ok)
		}
	}
	for p, want := range map[string][2]string{
		"package/lodash/dist-tags":            {"lodash", ""},
		"package/@acme/widget/dist-tags/beta": {"@acme/widget", "beta"},
	} {
		if pkg, tag, ok := parseDistTags(p); !ok || pkg != want[0] || tag != want[1] {
			t.Errorf("parseDistTags(%s) = %s %s %v", p, pkg, tag, ok)
		}
	}
	for _, bad := range []string{"package/lodash", "package/lodash/tags", "package/lodash/dist-tags/", "package/Up/dist-tags", "lodash/dist-tags"} {
		if _, _, ok := parseDistTags(bad); ok {
			t.Errorf("parseDistTags(%s) accepted", bad)
		}
	}
}

func TestAProxyOrAGroupRefusesEveryChangeOfAPackage(t *testing.T) {
	env := coretest.New(t, Format{})
	proxy := env.Repository(t, meta.Repository{Name: "npmjs", Format: "npm", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	env.Group(t, "npm-all", "npm", proxy)
	for _, repo := range []string{"npmjs", "npm-all"} {
		base := "/repository/default/" + repo + "/"
		for _, c := range []struct{ method, path, body string }{
			{http.MethodPut, "widget", `{"name":"widget","versions":{}}`},
			{http.MethodDelete, "widget/-rev/1", ""},
			{http.MethodDelete, "widget/-/widget-1.0.0.tgz/-rev/1", ""},
			{http.MethodPut, "-/package/widget/dist-tags/beta", `"1.0.0"`},
		} {
			if r := env.Do(t, c.method, base+c.path, strings.NewReader(c.body), nil); r.Status != http.StatusMethodNotAllowed {
				t.Errorf("%s %s%s = %d, want 405", c.method, base, c.path, r.Status)
			}
		}
	}
}

func TestAChangeOfAPackageThatDoesNotExistOrIsMalformedIsRefused(t *testing.T) {
	env := hostedWidget(t, "1.0.0")
	tags := "/repository/default/npm-private/-/package/@acme%2fwidget/dist-tags"
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/repository/default/npm-private/-/package/missing/dist-tags", "", http.StatusNotFound},
		{http.MethodPut, "/repository/default/npm-private/missing/-rev/1", `{"versions":{}}`, http.StatusNotFound},
		{http.MethodPut, tags + "/beta", `1.0.0`, http.StatusBadRequest},
		{http.MethodPost, tags + "/beta", `"1.0.0"`, http.StatusMethodNotAllowed},
		{http.MethodPatch, widget, `{}`, http.StatusMethodNotAllowed},
	} {
		if r := env.Do(t, c.method, c.path, strings.NewReader(c.body), nil); r.Status != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, r.Status, c.want)
		}
	}
}

func TestAnUnreadablePackumentFailsAChangeRatherThanBeingOverwritten(t *testing.T) {
	env := hostedWidget(t, "1.0.0")
	if _, err := env.Pool.Exec(t.Context(), `UPDATE assets SET blob_digest = repeat('0', 64) WHERE path = '@acme/widget'`); err != nil {
		t.Fatal(err)
	}
	if r := env.Do(t, http.MethodPut, widget, strings.NewReader(publishBody("@acme/widget", "1.1.0", "tar")), nil); r.Status < 500 {
		t.Errorf("a publication over an unreadable packument = %d, want a failure", r.Status)
	}
	if r := env.Do(t, http.MethodDelete, widget+"/-rev/1", nil, nil); r.Status < 500 {
		t.Errorf("an unpublication over an unreadable packument = %d, want a failure", r.Status)
	}
}

func TestAnAuditWhoseRemoteIsDownAnswersTheFailure(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "npmjs", Format: "npm", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	if r := env.Do(t, http.MethodPost, "/repository/default/npmjs/"+auditPath, strings.NewReader(`{}`), nil); r.Status != http.StatusBadGateway {
		t.Errorf("audit with the remote down = %d %s, want 502", r.Status, r.Body)
	}
}
