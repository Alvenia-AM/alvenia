// SPDX-License-Identifier: EUPL-1.2

package rubygems

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// helloYAML is a specification as gem build writes it, with a runtime and a development dependency.
const helloYAML = `--- !ruby/object:Gem::Specification
name: hello
version: !ruby/object:Gem::Version
  version: 1.0.0
platform: ruby
authors:
- Acme
email: dev@example.org
dependencies:
- !ruby/object:Gem::Dependency
  name: rack
  requirement: !ruby/object:Gem::Requirement
    requirements:
    - - ">="
      - !ruby/object:Gem::Version
        version: '2.0'
    - - "<"
      - !ruby/object:Gem::Version
        version: '4'
  type: :runtime
  prerelease: false
- !ruby/object:Gem::Dependency
  name: rake
  requirement: !ruby/object:Gem::Requirement
    requirements:
    - - ">="
      - !ruby/object:Gem::Version
        version: '0'
  type: :development
  prerelease: false
required_ruby_version: !ruby/object:Gem::Requirement
  requirements:
  - - ">="
    - !ruby/object:Gem::Version
      version: '3.0'
required_rubygems_version: !ruby/object:Gem::Requirement
  requirements:
  - - ">="
    - !ruby/object:Gem::Version
      version: '0'
rubygems_version: 3.6.9
specification_version: 4
summary: Hello
licenses:
- MIT
metadata:
  source_code_uri: https://example.org/hello
`

// gemFile builds a .gem: a tar holding metadata.gz.
func gemFile(
	t *testing.T,
	metadata string,
) []byte {
	t.Helper()
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(metadata))
	_ = w.Close()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: "metadata.gz", Mode: 0o644, Size: int64(gz.Len())}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(gz.Bytes())
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pushTo(
	t *testing.T,
	env *coretest.Env,
	address string,
	gem []byte,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPost, address+push, bytes.NewReader(gem), nil)
}

func TestIntegersAreWrittenAsRubyMarshalsThem(t *testing.T) {
	// Marshal.dump(n)[3..] in Ruby 3.4, after its "\x04\x08i".
	for n, want := range map[int]string{0: "\x00", 1: "\x06", 122: "\x7f", 123: "\x01\x7b", 255: "\x01\xff", 256: "\x02\x00\x01", 65536: "\x03\x00\x00\x01", 1 << 24: "\x04\x00\x00\x00\x01"} {
		var m marshal
		m.long(n)
		if got := m.b.String(); got != want {
			t.Errorf("long(%d) = %q, want %q", n, got, want)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a negative integer must be refused: a specification writes none")
		}
	}()
	var negative marshal
	negative.long(-1)
}

func TestAVersionIsWrittenAsRubyMarshalsIt(t *testing.T) {
	var m marshal
	m.b.WriteString("\x04\x08")
	m.version("1.2")
	// Marshal.dump(Gem::Version.new("1.2")) in Ruby 3.4.
	if got := m.b.String(); got != "\x04\bU:\x11Gem::Version[\x06I\"\b1.2\x06:\x06ET" {
		t.Errorf("version = %q", got)
	}
}

func TestAPushedGemIsIndexedForBundlerAndGemInstall(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "ruby", Format: "rubygems", Type: meta.Hosted})
	address := "/repository/default/ruby/"
	gem := gemFile(t, helloYAML)
	if r := pushTo(t, env, address, gem); r.Status != http.StatusOK || r.Body != "Successfully registered gem: hello-1.0.0" {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	sum := sha256.Sum256(gem)
	info := env.Do(t, http.MethodGet, address+"info/hello", nil, nil)
	if want := "---\n1.0.0 rack:>= 2.0&< 4|checksum:" + hex.EncodeToString(sum[:]) + ",ruby:>= 3.0\n"; info.Body != want {
		t.Errorf("info = %q, want %q", info.Body, want)
	}
	digest := md5.Sum([]byte(info.Body))
	versions := env.Do(t, http.MethodGet, address+"versions", nil, nil)
	if !strings.HasPrefix(versions.Body, "created_at: ") || !strings.HasSuffix(versions.Body, "---\nhello 1.0.0 "+hex.EncodeToString(digest[:])+"\n") {
		t.Errorf("versions = %q, want hello with the MD5 of its info", versions.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"names", nil, nil); r.Body != "---\nhello\n" {
		t.Errorf("names = %q", r.Body)
	}
	if r := env.Do(t, http.MethodGet, address+"gems/hello-1.0.0.gem", nil, nil); r.Body != string(gem) {
		t.Errorf("gem = %d", r.Status)
	}
	marshalled := env.Do(t, http.MethodGet, address+quick+"hello-1.0.0"+rzExt, nil, nil)
	z, err := zlib.NewReader(strings.NewReader(marshalled.Body))
	if err != nil {
		t.Fatalf("quick spec %d is not zlib: %v", marshalled.Status, err)
	}
	raw, _ := io.ReadAll(z)
	for _, want := range []string{"\x04\bu:\x17Gem::Specification", "\nhello", "o:\x14Gem::Dependency", ":\fruntime", ":\x10development", "\x08MIT"} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Errorf("quick spec lacks %q", want)
		}
	}
	for p, want := range map[string]int{"info/missing": 404, "info/bad!name": 404, quick + "missing-1.0" + rzExt: 404} {
		if r := env.Do(t, http.MethodGet, address+p, nil, nil); r.Status != want {
			t.Errorf("GET %s = %d, want %d", p, r.Status, want)
		}
	}
	for _, p := range []string{"versions", "info/hello", quick + "hello-1.0.0" + rzExt} {
		if r := env.Do(t, http.MethodHead, address+p, nil, nil); r.Status != http.StatusOK || r.Body != "" {
			t.Errorf("HEAD %s = %d %q", p, r.Status, r.Body)
		}
	}
	if r := env.Do(t, http.MethodPut, address+"gems/x-1.0.gem", strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") != "GET, HEAD, DELETE" {
		t.Errorf("PUT of a gem = %d, Allow %q", r.Status, r.Header.Get("Allow"))
	}
	f := Format{}
	if !f.Mutable("versions") || !f.Mutable("info/hello") || f.Mutable("gems/hello-1.0.0.gem") || f.Mutable(quick+"hello-1.0.0"+rzExt) || f.Name() != "rubygems" {
		t.Error("the index must be revalidated, a gem and its specification never")
	}
}

func TestAPushIsRefusedUnlessItIsANewValidGem(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "ruby", Format: "rubygems", Type: meta.Hosted})
	address := "/repository/default/ruby/"
	if r := pushTo(t, env, address, gemFile(t, helloYAML)); r.Status != http.StatusOK {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	if r := pushTo(t, env, address, gemFile(t, helloYAML)); r.Status != http.StatusConflict || !strings.Contains(r.Body, "Repushing") {
		t.Errorf("push again = %d %s, want 409", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		gem  []byte
		want string
	}{
		"not a gem": {[]byte("plain"), "archive"},
		"no metadata": {func() []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			_ = tw.WriteHeader(&tar.Header{Name: "data.tar.gz", Mode: 0o644})
			_ = tw.Close()
			return b.Bytes()
		}(), "no metadata.gz"},
		"not gzipped": {func() []byte {
			var b bytes.Buffer
			tw := tar.NewWriter(&b)
			_ = tw.WriteHeader(&tar.Header{Name: "metadata.gz", Mode: 0o644, Size: 1})
			_, _ = tw.Write([]byte("x"))
			_ = tw.Close()
			return b.Bytes()
		}(), "not gzipped"},
		"not YAML":    {gemFile(t, "{"), "not valid"},
		"bad name":    {gemFile(t, strings.Replace(helloYAML, "name: hello", "name: he/llo", 1)), "invalid gem name"},
		"bad version": {gemFile(t, strings.Replace(helloYAML, "version: 1.0.0", "version: one", 1)), "invalid version"},
		// 1.0-linux would share its index key and file with version 1.0 for platform linux.
		"dashed version": {gemFile(t, strings.Replace(helloYAML, "version: 1.0.0", "version: 1.0-linux", 1)), "invalid version"},
		"bad platform":   {gemFile(t, strings.Replace(helloYAML, "platform: ruby", "platform: a/b", 1)), "invalid platform"},
		"bad operator":   {gemFile(t, strings.Replace(helloYAML, `- - "<"`, `- - "=~"`, 1)), "invalid requirement"},
		"bad dep type":   {gemFile(t, strings.Replace(helloYAML, "type: :development", "type: :other", 1)), "invalid dependency"},
		"bad req shape":  {gemFile(t, strings.Replace(helloYAML, `    - - "<"`+"\n", `    - - "<"`+"\n      - x\n", 1)), "requirement"},
	} {
		if r := pushTo(t, env, address, c.gem); r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: push = %d %s, want 422 with %q", name, r.Status, r.Body, c.want)
		}
	}
}

func TestAPlatformGemAndAnAddressListAreKeptAsTheyAre(t *testing.T) {
	native := strings.Replace(strings.Replace(helloYAML, "platform: ruby", "platform: x86_64-linux", 1), "email: dev@example.org", "email:\n- a@example.org\n- b@example.org", 1)
	s, err := readSpec(bytes.NewReader(gemFile(t, native)))
	if err != nil {
		t.Fatal(err)
	}
	if s.full() != "hello-1.0.0-x86_64-linux" || len(s.Email) != 2 || !strings.HasPrefix(s.infoLine(), "1.0.0-x86_64-linux ") {
		t.Errorf("spec = %+v", s)
	}
	plain := spec{Name: "a", Version: "1.0", Platform: "ruby", Checksum: "00", Rubygems: requirement{{op: ">", version: "1.3.1"}}}
	if got := plain.infoLine(); got != "1.0 |checksum:00,rubygems:> 1.3.1" {
		t.Errorf("a line of no dependency = %q", got)
	}
	var r requirement
	if err := r.UnmarshalJSON([]byte(`"bad"`)); err == nil {
		t.Error("a requirement of no operator must be refused")
	}
}

// rubygemsOrg serves the compact index of rack, which the hosted repository also holds a version of.
func rubygemsOrg(
	t *testing.T,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions":
			_, _ = w.Write([]byte("created_at: 2026-01-01T00:00:00Z\n---\nrack 3.0.0,3.1.0 aaaa\n"))
		case "/names":
			// No newline at its end: the hosted names must still start their own lines.
			_, _ = w.Write([]byte("---\nrack"))
		case "/info/rack":
			// CRLF, which the merged info must not carry into its lines.
			_, _ = w.Write([]byte("---\r\n3.0.0 |checksum:r1\r\n3.1.0 |checksum:r2\r\n"))
		case "/quick/Marshal.4.8/rack-3.1.0.gemspec.rz":
			_, _ = w.Write([]byte("remote spec"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAGroupAppendsItsHostedGemsToTheRemoteIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "ruby", Format: "rubygems", Type: meta.Hosted})
	rack := strings.Replace(strings.Replace(helloYAML, "name: hello", "name: rack", 1), "version: 1.0.0", "version: 3.1.0", 1)
	// A gem whose name starts with rack- is none of rack's versions.
	rackTest := strings.Replace(strings.Replace(helloYAML, "name: hello", "name: rack-test", 1), "version: 1.0.0", "version: 9.9.9", 1)
	for _, yaml := range []string{helloYAML, rack, rackTest} {
		if r := pushTo(t, env, "/repository/default/ruby/", gemFile(t, yaml)); r.Status != http.StatusOK {
			t.Fatalf("push = %d %s", r.Status, r.Body)
		}
	}
	proxy := env.Repository(t, meta.Repository{Name: "rubygems-org", Format: "rubygems", Type: meta.Proxy, RemoteURL: rubygemsOrg(t).URL, MetadataMaxAge: 3600e9})
	group := env.Group(t, "ruby-all", "rubygems", hosted, proxy)
	at := "/repository/default/" + group.Name + "/"
	info := env.Do(t, http.MethodGet, at+"info/rack", nil, nil)
	lines := strings.Split(strings.TrimSpace(info.Body), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "3.1.0 ") || strings.Contains(lines[1], "r2") || lines[2] != "3.0.0 |checksum:r1" || strings.Contains(info.Body, "\r") {
		t.Fatalf("merged info = %q, want the hosted 3.1.0 then the remote 3.0.0", info.Body)
	}
	digest := md5.Sum([]byte(info.Body))
	versions := env.Do(t, http.MethodGet, at+"versions", nil, nil)
	if !strings.Contains(versions.Body, "---\nrack 3.0.0,3.1.0 aaaa\nhello 1.0.0 ") || !strings.Contains(versions.Body, "\nrack 3.1.0 "+hex.EncodeToString(digest[:])+"\nrack-test 9.9.9 ") {
		t.Errorf("versions = %q, want the remote's lines, then rack with the merged info's MD5", versions.Body)
	}
	if r := env.Do(t, http.MethodGet, at+"names", nil, nil); r.Body != "---\nrack\nhello\nrack-test\n" {
		t.Errorf("names = %q, want rack once, though hosted too", r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/rubygems-org/"+quick+"rack-3.1.0"+rzExt, nil, nil); r.Body != "remote spec" {
		t.Errorf("proxied quick spec = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, at+quick+"rack-3.1.0"+rzExt, nil, nil); !strings.HasPrefix(r.Body, "x") {
		t.Errorf("a hosted quick spec through the group = %d, want it computed, zlib-compressed", r.Status)
	}
}

func TestAGroupWhoseRemoteFailsStillListsItsHostedGems(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "ruby", Format: "rubygems", Type: meta.Hosted})
	if r := pushTo(t, env, "/repository/default/ruby/", gemFile(t, helloYAML)); r.Status != http.StatusOK {
		t.Fatalf("push = %d %s", r.Status, r.Body)
	}
	var infos atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/info/") {
			infos.Add(1)
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	down := env.Repository(t, meta.Repository{Name: "down", Format: "rubygems", Type: meta.Proxy, RemoteURL: srv.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "ruby-all", "rubygems", hosted, down)
	if r := env.Do(t, http.MethodGet, "/repository/default/ruby-all/versions", nil, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, "\nhello 1.0.0 ") {
		t.Errorf("versions = %d %q, want the hosted gem", r.Status, r.Body)
	}
	// A remote whose versions failed is not asked once more for each hosted gem.
	if n := infos.Load(); n != 0 {
		t.Errorf("the failing remote was asked %d info files", n)
	}
	env.Group(t, "down-all", "rubygems", down)
	if r := env.Do(t, http.MethodGet, "/repository/default/down-all/versions", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("versions of a group whose only remote fails = %d, want 502", r.Status)
	}
}

func TestAnUnreadableRecordFailsTheIndex(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "ruby", Format: "rubygems", Type: meta.Hosted})
	if _, err := env.DB.SaveAsset(context.Background(), meta.AssetInput{Repository: repo, Path: gems + "bad-1.0.gem", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "application/octet-stream", Attributes: []byte(`{"name":"bad","ruby":"nonsense"}`)}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"versions", "info/bad", quick + "bad-1.0" + rzExt} {
		if r := env.Do(t, http.MethodGet, "/repository/default/ruby/"+p, nil, nil); r.Status != http.StatusInternalServerError {
			t.Errorf("%s = %d, want 500", p, r.Status)
		}
	}
}

func TestASpecificationReadsTwiceAsOnceAndAnEmptyEmailIsNoAddress(t *testing.T) {
	var s spec
	for range 2 {
		if err := yaml.Unmarshal([]byte(strings.Replace(helloYAML, "email: dev@example.org", "email:", 1)), &s); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.Ruby.String(); got != ">= 3.0" {
		t.Errorf("required ruby read twice = %q, want >= 3.0", got)
	}
	if len(s.Email) != 0 {
		t.Errorf("email: with no value = %q, want no address", s.Email)
	}
}

func TestARemoteListOfAnEndlessHeaderLineFails(t *testing.T) {
	var out bytes.Buffer
	err := copyBody(&out, strings.NewReader(strings.Repeat("x", 8192)+"\n---\nrake 1.0 abc\n"), nil)
	if !errors.Is(err, core.ErrRemote) || out.Len() != 0 {
		t.Errorf("copyBody = %v, wrote %q; want a remote error and nothing written", err, out.String())
	}
}
