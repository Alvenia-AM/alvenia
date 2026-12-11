// SPDX-License-Identifier: EUPL-1.2

package cargo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// publishBody frames metadata and crate as cargo publish sends them.
func publishBody(
	metadata string,
	crate []byte,
) []byte {
	var b bytes.Buffer
	frame(&b, []byte(metadata))
	frame(&b, crate)
	return b.Bytes()
}

// frame writes data after its little-endian 32-bit length.
func frame(
	b *bytes.Buffer,
	data []byte,
) {
	n := len(data)
	if n > math.MaxUint32 {
		panic("a frame holds 4 GiB at most")
	}
	_ = binary.Write(b, binary.LittleEndian, uint32(n))
	b.Write(data)
}

const helloMeta = `{"name":"Hello_World","vers":"0.1.0","deps":[` +
	`{"name":"serde","version_req":"^1","features":["derive"],"optional":false,"default_features":true,"target":null,"kind":"normal","registry":null,"explicit_name_in_toml":null},` +
	`{"name":"log","version_req":"^0.4","features":[],"optional":true,"default_features":true,"target":null,"kind":"normal","registry":null,"explicit_name_in_toml":"logger"}],` +
	`"features":{"default":["dep:logger"]},"links":null,"rust_version":"1.70"}`

func publishTo(
	t *testing.T,
	env *coretest.Env,
	address string,
	body []byte,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPut, address+publish, bytes.NewReader(body), nil)
}

func TestTheIndexPathFollowsCargosLayout(t *testing.T) {
	for name, want := range map[string]string{"a": "1/a", "ab": "2/ab", "Syn": "3/s/syn", "Serde_Json": "se/rd/serde_json"} {
		if got := indexPath(name); got != want {
			t.Errorf("indexPath(%s) = %s, want %s", name, got, want)
		}
	}
	f := Format{}
	if !f.Mutable("config.json") || !f.Mutable("se/rd/serde") || f.Mutable(downloadPath("serde", "1.0.0")) || f.Name() != "cargo" || f.MaxUpload() <= 10<<20 {
		t.Error("the index and config.json must be revalidated, a crate never; and a crate of 10 MiB must fit")
	}
}

func TestAPublishedCrateIsIndexedAndDownloaded(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "rust", Format: "cargo", Type: meta.Hosted})
	address := "/repository/default/rust/"
	crate := []byte("crate bytes")
	if r := publishTo(t, env, address, publishBody(helloMeta, crate)); r.Status != http.StatusOK || !strings.Contains(r.Body, `"warnings"`) {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	config := env.Do(t, http.MethodGet, address+"config.json", nil, nil)
	if !strings.Contains(config.Body, `"dl":"`+env.URL+address+"api/v1/crates"+`"`) || !strings.Contains(config.Body, `"api":"`+env.URL+strings.TrimSuffix(address, "/")+`"`) || !strings.Contains(config.Body, `"auth-required":true`) {
		t.Errorf("config.json = %s", config.Body)
	}
	index := env.Do(t, http.MethodGet, address+"he/ll/hello_world", nil, nil)
	var line indexLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(index.Body)), &line); err != nil {
		t.Fatalf("index %q: %v", index.Body, err)
	}
	sum := sha256.Sum256(crate)
	if line.Name != "Hello_World" || line.Vers != "0.1.0" || line.Cksum != hex.EncodeToString(sum[:]) || line.V != 2 || *line.RustVersion != "1.70" {
		t.Errorf("index line = %+v", line)
	}
	if len(line.Deps) != 2 || line.Deps[0].Req != "^1" || line.Deps[1].Name != "logger" || *line.Deps[1].Package != "log" {
		t.Errorf("deps = %+v, want serde, then log renamed logger", line.Deps)
	}
	// Cargo downloads by the name as published.
	for _, name := range []string{"Hello_World", "hello_world"} {
		if r := env.Do(t, http.MethodGet, address+"api/v1/crates/"+name+"/0.1.0/download", nil, nil); r.Status != http.StatusOK || r.Body != string(crate) {
			t.Errorf("download as %s = %d %q", name, r.Status, r.Body)
		}
	}
	for p, want := range map[string]int{"he/ll/missing": http.StatusNotFound, "xx/yy/hello_world": http.StatusNotFound, "he/ll/bad!name": http.StatusNotFound} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != want {
			t.Errorf("GET %s = %d, want %d", p, r.Status, want)
		}
	}
	if r := env.Do(t, http.MethodHead, address+"he/ll/hello_world", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD index = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodHead, address+"config.json", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD config.json = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPut, address+"api/v1/crates/x/1.0.0/download", strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") != "GET, HEAD, DELETE" {
		t.Errorf("PUT of a crate path = %d, Allow %q, want 405: cargo publishes to api/v1/crates/new", r.Status, r.Header.Get("Allow"))
	}
	// A deletion names the crate as published too.
	if r := env.Do(t, http.MethodDelete, address+"api/v1/crates/Hello_World/0.1.0/download", nil, nil); r.Status != http.StatusNoContent {
		t.Errorf("DELETE by the published name = %d, want 204", r.Status)
	}
	if r := env.Do(t, http.MethodGet, address+"api/v1/crates/hello_world/0.1.0/download", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("download once deleted = %d, want 404", r.Status)
	}
}

func TestAVersionOneOfCargoFeaturesIsKeptForOlderCargos(t *testing.T) {
	line := published{Name: "a", Vers: "1.0.0", Features: map[string][]string{"x": {"y"}}}.line("00")
	if line.V != 1 || len(line.Deps) != 0 {
		t.Errorf("line = %+v, want version 1 and no deps", line)
	}
	if raw, _ := json.Marshal(published{Name: "a", Vers: "1.0.0"}.line("00")); !strings.Contains(string(raw), `"features":{}`) || !strings.Contains(string(raw), `"deps":[]`) {
		t.Errorf("line without features = %s, want an empty map and list, as cargo parses them", raw)
	}
	if raw, _ := json.Marshal(published{Deps: []publishedDep{{Name: "b"}}}.line("00")); !strings.Contains(string(raw), `"features":[]`) {
		t.Errorf("a dependency without features = %s, want an empty list", raw)
	}
	if published.line(published{Features: map[string][]string{"x": {"a?/b"}}}, "").V != 2 {
		t.Error("a weak dependency feature needs version 2")
	}
}

func TestAPublishIsRefusedUnlessItIsANewWellFormedVersion(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "rust", Format: "cargo", Type: meta.Hosted})
	address := "/repository/default/rust/"
	good := publishBody(`{"name":"hello","vers":"1.0.0"}`, []byte("c"))
	if r := publishTo(t, env, address, good); r.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	// SemVer prereleases: a number without a leading zero, or an identifier with a letter or a dash.
	for _, v := range []string{"2.0.0-0", "2.0.0-rc.1", "2.0.0-0a.10", "2.0.0-alpha+build.07"} {
		if r := publishTo(t, env, address, publishBody(`{"name":"hello","vers":"`+v+`"}`, []byte("c"))); r.Status != http.StatusOK {
			t.Errorf("publish %s = %d %s", v, r.Status, r.Body)
		}
	}
	huge := make([]byte, 4)
	binary.LittleEndian.PutUint32(huge, maxMetadata+1)
	short := publishBody(`{"name":"hello","vers":"2.0.0"}`, []byte("crate"))
	for name, c := range map[string]struct {
		body []byte
		want string
	}{
		"again":           {good, "already exists"},
		"empty":           {nil, "no metadata length"},
		"huge metadata":   {huge, "larger than 1 MiB"},
		"short metadata":  {append([]byte{9, 0, 0, 0}, "{}"...), "shorter than announced"},
		"not JSON":        {publishBody("{", nil), "invalid metadata"},
		"bad name":        {publishBody(`{"name":"9lives","vers":"1.0.0"}`, []byte("c")), "invalid crate name or version"},
		"bad version":     {publishBody(`{"name":"hello","vers":"v1.0"}`, []byte("c")), "invalid crate name or version"},
		"short version":   {publishBody(`{"name":"hello","vers":"1.2"}`, []byte("c")), "invalid crate name or version"},
		"leading zero":    {publishBody(`{"name":"hello","vers":"1.02.0"}`, []byte("c")), "invalid crate name or version"},
		"zero prerelease": {publishBody(`{"name":"hello","vers":"1.0.0-01"}`, []byte("c")), "invalid crate name or version"},
		"no crate":        {good[:len(good)-5], "no crate after the metadata"},
		"truncated crate": {short[:len(short)-2], "shorter than announced"},
	} {
		r := publishTo(t, env, address, c.body)
		if r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) || !strings.Contains(r.Body, `"errors":[{"detail"`) {
			t.Errorf("%s: publish = %d %s, want 400 with %q in cargo's form", name, r.Status, r.Body, c.want)
		}
	}
}

// cratesIO serves an index file and a config.json whose dl is a template, like crates.io's mirrors.
func cratesIO(
	t *testing.T,
	dl string,
	index string,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config.json":
			_, _ = w.Write([]byte(`{"dl":"` + srv.URL + dl + `"}`))
		case "/se/rd/serde":
			_, _ = w.Write([]byte(index))
		case "/sy/n_/syn_broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/sy/n_/syn_steered":
			_, _ = w.Write([]byte(`{"name":"syn_steered","vers":"1.0.0","cksum":"../../elsewhere?"}`))
		// The remote names the crate Serde: its downloads need that case.
		case "/dl/Serde/1.0.0/download", "/files/se/rd/Se/rd/Serde-1.0.0-" + remoteSum + ".crate":
			_, _ = w.Write([]byte("remote crate"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// remoteSum is the checksum the remote index gives its serde 1.0.0.
var remoteSum = strings.Repeat("a", 64)

func TestAProxyFetchesFromItsRemoteAndAGroupMergesTheIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	index := `{"name":"Serde","vers":"1.0.0","deps":[],"cksum":"` + remoteSum + `","features":{},"yanked":false}` + "\n\n" + `{"name":"Serde","vers":"2.0.0","deps":[],"cksum":"bb","features":{},"yanked":false}` + "\n"
	hosted := env.Repository(t, meta.Repository{Name: "rust", Format: "cargo", Type: meta.Hosted})
	if r := publishTo(t, env, "/repository/default/rust/", publishBody(`{"name":"serde","vers":"1.0.0"}`, []byte("ours"))); r.Status != http.StatusOK {
		t.Fatalf("publish = %d %s", r.Status, r.Body)
	}
	for name, dl := range map[string]string{"plain": "/dl", "template": "/files/{lowerprefix}/{prefix}/{crate}-{version}-{sha256-checksum}.crate"} {
		proxy := env.Repository(t, meta.Repository{Name: "crates-" + name, Format: "cargo", Type: meta.Proxy, RemoteURL: cratesIO(t, dl, index).URL + "/", MetadataMaxAge: 3600e9})
		if r := env.Do(t, http.MethodGet, "/repository/default/crates-"+name+"/api/v1/crates/serde/1.0.0/download", nil, nil); r.Status != http.StatusOK || r.Body != "remote crate" {
			t.Errorf("%s: proxied download = %d %q", name, r.Status, r.Body)
		}
		group := env.Group(t, "rust-"+name, "cargo", hosted, proxy)
		merged := env.Do(t, http.MethodGet, "/repository/default/"+group.Name+"/se/rd/serde", nil, nil)
		lines := strings.Split(strings.TrimSpace(merged.Body), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], `"vers":"1.0.0"`) || strings.Contains(lines[0], remoteSum) || !strings.Contains(lines[1], `"cksum":"bb"`) {
			t.Errorf("%s: merged index = %q, want the hosted 1.0.0 then the remote 2.0.0", name, merged.Body)
		}
	}
}

func TestAProxyDownloadsOnlyWhatItsRemoteIndexLists(t *testing.T) {
	env := coretest.New(t, Format{})
	index := `{"name":"Serde","vers":"1.0.0","deps":[],"cksum":"` + remoteSum + `","features":{},"yanked":false}` + "\n"
	env.Repository(t, meta.Repository{Name: "crates", Format: "cargo", Type: meta.Proxy, RemoteURL: cratesIO(t, "/dl", index).URL, MetadataMaxAge: 3600e9})
	for p, want := range map[string]int{
		"serde/2.0.0/download":       http.StatusNotFound,
		"missing/1.0.0/download":     http.StatusNotFound,
		"syn_broken/1.0.0/download":  http.StatusBadGateway,
		"syn_steered/1.0.0/download": http.StatusBadGateway,
		"serde/1.0.0/other":          http.StatusNotFound,
		"serde/1.0/download":         http.StatusNotFound,
		"9serde/1.0.0/download":      http.StatusNotFound,
		"serde/1.0.0/download/extra": http.StatusNotFound,
	} {
		if r := env.Do(t, http.MethodGet, "/repository/default/crates/api/v1/crates/"+p, nil, nil); r.Status != want {
			t.Errorf("download %s = %d, want %d", p, r.Status, want)
		}
	}
}

func TestAProxyWhoseRemoteHasNoDownloadAddressFails(t *testing.T) {
	env := coretest.New(t, Format{})
	for name, config := range map[string]string{"empty": `{}`, "broken": `{`, "absent": ""} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if config == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(config))
		}))
		t.Cleanup(srv.Close)
		env.Repository(t, meta.Repository{Name: "crates-" + name, Format: "cargo", Type: meta.Proxy, RemoteURL: srv.URL, MetadataMaxAge: 3600e9})
		if r := env.Do(t, http.MethodGet, "/repository/default/crates-"+name+"/api/v1/crates/serde/1.0.0/download", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("%s config.json: download = %d, want 502", name, r.Status)
		}
	}
}

func TestAGroupRefusesARemoteIndexTooLarge(t *testing.T) {
	env := coretest.New(t, Format{})
	proxy := env.Repository(t, meta.Repository{Name: "crates", Format: "cargo", Type: meta.Proxy, RemoteURL: cratesIO(t, "/dl", strings.Repeat("x", maxRemoteIndex+1)).URL, MetadataMaxAge: 3600e9})
	env.Group(t, "rust-all", "cargo", proxy)
	if r := env.Do(t, http.MethodGet, "/repository/default/rust-all/se/rd/serde", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("index = %d, want 502", r.Status)
	}
}

func TestAnUnreadableRecordFailsTheIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "rust", Format: "cargo", Type: meta.Hosted})
	for p, attributes := range map[string]string{downloadPath("serde", "1.0.0"): `{"vers":""}`, downloadPath("syn", "1.0.0"): `"text"`} {
		if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: p, Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/x-tar", Attributes: []byte(attributes)}); err != nil {
			t.Fatal(err)
		}
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/rust/se/rd/serde", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("index of a crate with no readable version = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/rust/3/s/syn", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("index of a crate whose record is no object = %d, want 404", r.Status)
	}
}
