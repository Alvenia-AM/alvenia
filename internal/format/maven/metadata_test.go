// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestAGroupMergesTheMavenMetadataOfItsMembers(t *testing.T) {
	remote := map[string]string{
		"/com/acme/maven-metadata.xml": `<?xml version="1.0"?><metadata xmlns="http://maven.apache.org/METADATA/1.1.0"><plugins>` +
			`<plugin><prefix>acme</prefix><artifactId>theirs-maven-plugin</artifactId></plugin>` +
			`<plugin><prefix>other</prefix><artifactId>other-maven-plugin</artifactId></plugin></plugins></metadata>`,
		"/com/acme/lib/maven-metadata.xml": `<metadata><groupId>com.acme</groupId><artifactId>lib</artifactId><versioning>` +
			`<latest>2.0-rc-1</latest><release>1.9</release><versions><version>1.2</version><version>1.9</version>` +
			`<version>2.0-rc-1</version></versions><lastUpdated>20250101000000</lastUpdated></versioning></metadata>`,
		"/com/acme/lib/2.0-SNAPSHOT/maven-metadata.xml": `<metadata><groupId>com.acme</groupId><artifactId>lib</artifactId>` +
			`<version>2.0-SNAPSHOT</version><versioning><snapshot><timestamp>20251231.235959</timestamp><buildNumber>9</buildNumber>` +
			`</snapshot><lastUpdated>20251231235959</lastUpdated></versioning></metadata>`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := remote[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "releases", Format: "maven2", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "central", Format: "maven2", Type: meta.Proxy, RemoteURL: server.URL})
	env.Group(t, "public", "maven2", hosted, proxy)
	// As Maven 3.9 deploys a release: no latest.
	hostedLib := `<metadata><groupId>com.acme</groupId><artifactId>lib</artifactId><versioning><release>2.1</release>` +
		`<versions><version>1.2</version><version>1.10</version><version>2.1</version></versions><lastUpdated>20260101000000</lastUpdated></versioning></metadata>`
	for p, body := range map[string]string{
		"com/acme/maven-metadata.xml":     `<metadata><plugins><plugin><name>Acme</name><prefix>acme</prefix><artifactId>acme-maven-plugin</artifactId></plugin></plugins></metadata>`,
		"com/acme/lib/maven-metadata.xml": hostedLib,
		"com/acme/lib/2.0-SNAPSHOT/maven-metadata.xml": `<metadata><groupId>com.acme</groupId><artifactId>lib</artifactId><version>2.0-SNAPSHOT</version>` +
			`<versioning><snapshot><timestamp>20260102.000000</timestamp><buildNumber>3</buildNumber></snapshot><lastUpdated>20260102000000</lastUpdated>` +
			`<snapshotVersions><snapshotVersion><extension>jar</extension><value>2.0-20260102.000000-3</value></snapshotVersion></snapshotVersions></versioning></metadata>`,
		"com/acme/lib/1.10/lib-1.10.jar": "jar",
	} {
		if r := env.Do(t, http.MethodPut, "/repository/default/releases/"+p, strings.NewReader(body), nil); r.Status != http.StatusCreated {
			t.Fatalf("deploy %s = %d %s", p, r.Status, r.Body)
		}
	}
	group := "/repository/default/public/"
	read := func(p string) (metadata, string) {
		r := env.Do(t, http.MethodGet, group+p, nil, nil)
		var m metadata
		if err := xml.Unmarshal([]byte(r.Body), &m); err != nil || r.Status != http.StatusOK {
			t.Fatalf("%s = %d %s", p, r.Status, r.Body)
		}
		return m, r.Body
	}

	m, body := read("com/acme/lib/maven-metadata.xml")
	if v := m.Versioning; v == nil || !slices.Equal(v.Versions, []string{"1.2", "1.9", "1.10", "2.0-rc-1", "2.1"}) || v.Latest != "2.1" || v.Release != "2.1" || v.LastUpdated != "20260101000000" {
		t.Errorf("merged artifact metadata = %s, want every version in Maven's order, the highest release and latest", body)
	}
	sha, md := sha1.Sum([]byte(body)), md5.Sum([]byte(body))
	for suffix, want := range map[string]string{".sha1": hex.EncodeToString(sha[:]), ".md5": hex.EncodeToString(md[:])} {
		if r := env.Do(t, http.MethodGet, group+"com/acme/lib/maven-metadata.xml"+suffix, nil, nil); r.Status != http.StatusOK || r.Body != want {
			t.Errorf("%s = %d %q, want the digest of the merged file %q", suffix, r.Status, r.Body, want)
		}
	}
	head := env.Do(t, http.MethodHead, group+"com/acme/lib/maven-metadata.xml", nil, nil)
	if head.Status != http.StatusOK || head.Body != "" || head.Header.Get("Content-Length") == "" || head.Header.Get("ETag") == "" {
		t.Errorf("HEAD = %d %q %v", head.Status, head.Body, head.Header)
	}
	if r := env.Do(t, http.MethodGet, group+"com/acme/lib/maven-metadata.xml", nil, http.Header{"If-None-Match": {head.Header.Get("ETag")}}); r.Status != http.StatusNotModified {
		t.Errorf("a client holding the merged file = %d, want 304", r.Status)
	}
	if r := env.Do(t, http.MethodGet, group+"com/acme/lib/maven-metadata.xml.asc", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("signature of a merged file = %d, want 404", r.Status)
	}

	plugins, body := read("com/acme/maven-metadata.xml")
	if len(plugins.Plugins) != 2 || plugins.Plugins[0].ArtifactID != "acme-maven-plugin" || plugins.Plugins[1].Prefix != "other" {
		t.Errorf("merged plugins = %s, want every prefix, the first member winning one", body)
	}
	snap, body := read("com/acme/lib/2.0-SNAPSHOT/maven-metadata.xml")
	if v := snap.Versioning; v == nil || v.Snapshot == nil || v.Snapshot.Timestamp != "20260102.000000" || len(v.SnapshotVersions) != 1 || v.LastUpdated != "20260102000000" {
		t.Errorf("merged snapshot metadata = %s, want the newest deployment with its files", body)
	}

	if r := env.Do(t, http.MethodGet, group+"com/acme/lib/1.10/lib-1.10.jar", nil, nil); r.Status != http.StatusOK || r.Body != "jar" {
		t.Errorf("a file through the group = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, group+"com/acme/missing/maven-metadata.xml", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("metadata no member has = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/releases/com/acme/lib/maven-metadata.xml", nil, nil); r.Body != hostedLib {
		t.Errorf("a hosted repository rewrote its own metadata: %s", r.Body)
	}
}
