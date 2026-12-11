// SPDX-License-Identifier: EUPL-1.2

package apt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// helloControl is a control file as dpkg-deb writes it, with a field going over two lines.
const helloControl = `Package: hello
Version: 1.0-1
Architecture: amd64
Maintainer: Acme <dev@example.org>
Description: says hello
 from Alvenia.
`

// controlOfPackage is a control file of a package of name, version and architecture.
func controlOfPackage(
	name string,
	version string,
	architecture string,
) string {
	return "Package: " + name + "\nVersion: " + version + "\nArchitecture: " + architecture + "\nDescription: x\n"
}

// deb builds a .deb holding control, its control.tar compressed as compression says: gz, xz, zst or none.
func deb(
	t *testing.T,
	control string,
	compression string,
) []byte {
	t.Helper()
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	if err := tw.WriteHeader(&tar.Header{Name: "./control", Mode: 0o644, Size: int64(len(control)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte(control))
	_ = tw.Close()
	var member bytes.Buffer
	switch compression {
	case "gz":
		z := gzip.NewWriter(&member)
		_, _ = z.Write(tarball.Bytes())
		_ = z.Close()
	case "xz":
		z, err := xz.NewWriter(&member)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = z.Write(tarball.Bytes())
		_ = z.Close()
	case "zst":
		z, err := zstd.NewWriter(&member)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = z.Write(tarball.Bytes())
		_ = z.Close()
	default:
		member = tarball
	}
	name := "control.tar"
	if compression != "" {
		name += "." + compression
	}
	var b bytes.Buffer
	b.WriteString("!<arch>\n")
	for _, m := range []struct {
		name string
		data []byte
	}{{"debian-binary", []byte("2.0\n")}, {name, member.Bytes()}, {"data.tar.gz", []byte("x")}} {
		fmt.Fprintf(&b, "%-16s%-12s%-6s%-6s%-8s%-10d`\n", m.name+"/", "0", "0", "0", "100644", len(m.data))
		b.Write(m.data)
		if len(m.data)%2 == 1 {
			b.WriteString("\n")
		}
	}
	return b.Bytes()
}

// newHosted serves a hosted APT repository "apt", created through the API so it gets its signing key.
func newHosted(
	t *testing.T,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories", strings.NewReader(`{"name": "apt", "format": "apt", "type": "hosted", "blob_store": "default"}`), http.Header{"Content-Type": {"application/json"}})
	if r.Status != http.StatusCreated {
		t.Fatalf("create = %d %s", r.Status, r.Body)
	}
	return env
}

func put(
	t *testing.T,
	env *coretest.Env,
	path string,
	body []byte,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPut, "/repository/default/apt/"+path, bytes.NewReader(body), nil)
}

func get(
	t *testing.T,
	env *coretest.Env,
	path string,
) string {
	t.Helper()
	r := env.Do(t, http.MethodGet, "/repository/default/apt/"+path, nil, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, r.Status, r.Body)
	}
	return r.Body
}

func TestOnlyTheIndexesAreMutable(t *testing.T) {
	var f Format
	if !f.Mutable("dists/bookworm/InRelease") || f.Mutable("pool/bookworm/main/h/hello/hello_1.0-1_amd64.deb") {
		t.Error("Mutable must hold for dists/ only")
	}
}

func TestAPackageGoesToItsPoolAndIntoSignedIndexes(t *testing.T) {
	env := newHosted(t)
	hello := deb(t, helloControl, "xz")
	r := put(t, env, "hello.deb?distribution=bookworm", hello)
	if r.Status != http.StatusCreated || r.Header.Get("Location") != "pool/bookworm/main/h/hello/hello_1.0-1_amd64.deb" {
		t.Fatalf("PUT = %d %s, location %q", r.Status, r.Body, r.Header.Get("Location"))
	}
	for _, p := range []struct{ path, body string }{
		{"pool/bookworm/main/libz/libzed/libzed1_2.0_arm64.deb?distribution=bookworm", "Package: libzed1\nSource: libzed (2.0)\nVersion: 1:2.0\nArchitecture: arm64\n"},
		{"tools.deb?distribution=bookworm&component=contrib", controlOfPackage("tools", "3.0", "all")},
		{"other.deb?distribution=trixie", controlOfPackage("other", "1.0", "amd64")},
	} {
		if r := put(t, env, p.path, deb(t, p.body, "gz")); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", p.path, r.Status, r.Body)
		}
	}
	release := get(t, env, "dists/bookworm/Release")
	for _, want := range []string{"Suite: bookworm\n", "Architectures: all amd64 arm64\n", "Components: contrib main\n", "Acquire-By-Hash: yes\n"} {
		if !strings.Contains(release, want) {
			t.Errorf("Release lacks %q:\n%s", want, release)
		}
	}
	// Each list is the one the Release vouches for.
	for _, p := range []string{"main/binary-amd64/Packages", "main/binary-amd64/Packages.gz", "contrib/binary-arm64/Packages", "contrib/binary-all/Packages"} {
		body := get(t, env, "dists/bookworm/"+p)
		sum := sha256.Sum256([]byte(body))
		if want := " " + hex.EncodeToString(sum[:]) + " " + fmt.Sprint(len(body)) + " " + p + "\n"; !strings.Contains(release, want) {
			t.Errorf("Release does not list %s as served:%s", p, want)
		}
	}
	packages := get(t, env, "dists/bookworm/main/binary-amd64/Packages")
	sum := sha256.Sum256(hello)
	if !strings.Contains(packages, "Package: hello\nVersion: 1.0-1\nArchitecture: amd64\nMaintainer: Acme <dev@example.org>\nDescription: says hello\n from Alvenia.\nFilename: pool/bookworm/main/h/hello/hello_1.0-1_amd64.deb\nSize: "+fmt.Sprint(len(hello))+"\nSHA256: "+hex.EncodeToString(sum[:])+"\n") {
		t.Errorf("amd64 Packages =\n%s", packages)
	}
	if strings.Contains(packages, "libzed1") || strings.Contains(packages, "other") {
		t.Errorf("amd64 Packages lists another architecture or distribution:\n%s", packages)
	}
	// A package of all goes with every architecture of its component.
	for _, p := range []string{"contrib/binary-arm64/Packages", "contrib/binary-all/Packages"} {
		if !strings.Contains(get(t, env, "dists/bookworm/"+p), "Package: tools\n") {
			t.Errorf("%s does not list the package of all", p)
		}
	}
	if !strings.Contains(get(t, env, "dists/bookworm/main/binary-arm64/Packages"), "Filename: pool/bookworm/main/libz/libzed/libzed1_2.0_arm64.deb\n") {
		t.Error("a lib source goes under libz/, and the file name has no epoch")
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/apt/pool/bookworm/main/h/hello/hello_1.0-1_amd64.deb", nil, nil); r.Body != string(hello) {
		t.Errorf("GET the package = %d", r.Status)
	}
	// Both signatures verify against the public key clients import.
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(get(t, env, "public.key")))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := clearsign.Decode([]byte(get(t, env, "dists/bookworm/InRelease")))
	if block == nil || strings.TrimRight(string(block.Plaintext), "\n") != strings.TrimRight(release, "\n") {
		t.Fatalf("InRelease does not hold the Release: %+v", block)
	}
	if _, err := block.VerifySignature(ring, nil); err != nil {
		t.Errorf("InRelease: %v", err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(ring, strings.NewReader(release), strings.NewReader(get(t, env, "dists/bookworm/Release.gpg")), nil); err != nil {
		t.Errorf("Release.gpg: %v", err)
	}
	for _, p := range []string{"dists/sid/Release", "dists/bookworm/main/binary-amd64/Packages.xz", "dists/Bad Name/Release"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/apt/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.Status)
		}
	}
	if r := env.Do(t, http.MethodHead, "/repository/default/apt/dists/bookworm/InRelease", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD InRelease = %d %q", r.Status, r.Body)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewPackage(t *testing.T) {
	env := newHosted(t)
	if r := put(t, env, "hello.deb?distribution=bookworm", deb(t, helloControl, "zst")); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":              {"hello.deb?distribution=bookworm", deb(t, helloControl, ""), "already exists"},
		"no distribution":    {"hello.deb", deb(t, helloControl, "gz"), "name the distribution"},
		"bad component":      {"hello.deb?distribution=bookworm&component=a/b", deb(t, helloControl, "gz"), "name the distribution"},
		"not a .deb name":    {"hello.rpm?distribution=bookworm", deb(t, helloControl, "gz"), "not a .deb"},
		"not an ar":          {"x.deb?distribution=bookworm", []byte("plain"), "no ar archive"},
		"no control member":  {"x.deb?distribution=bookworm", []byte("!<arch>\n"), "no control.tar"},
		"control cut short":  {"x.deb?distribution=bookworm", []byte("!<arch>\n" + fmt.Sprintf("%-16s%-12s%-6s%-6s%-8s%-10d`\n", "control.tar.gz/", "0", "0", "0", "100644", 1000) + "short"), "cut short"},
		"no control file":    {"x.deb?distribution=sid", deb(t, "", "gz"), "invalid package name"},
		"bad name":           {"x.deb?distribution=sid", deb(t, controlOfPackage("Hello", "1.0", "amd64"), "gz"), "invalid package name"},
		"bad version":        {"x.deb?distribution=sid", deb(t, controlOfPackage("hello", "1.0/../x", "amd64"), "gz"), "invalid version"},
		"bad architecture":   {"x.deb?distribution=sid", deb(t, controlOfPackage("hello", "1.0", "AMD64"), "gz"), "invalid architecture"},
		"elsewhere":          {"pool/x/hello.deb?distribution=sid", deb(t, helloControl, "gz"), "goes to pool/sid/main/h/hello/hello_1.0-1_amd64.deb"},
		"continuation first": {"x.deb?distribution=sid", deb(t, " Package: x\n", "gz"), "starts with a continuation"},
		"not a field":        {"x.deb?distribution=sid", deb(t, "Package hello\n", "gz"), "invalid control line"},
		"a field twice":      {"x.deb?distribution=sid", deb(t, helloControl+"package: other\n", "gz"), "appears twice"},
	} {
		if r := put(t, env, c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

func TestAProxyPassesItsRemoteOnAndOffersNoGroup(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dists/bookworm/InRelease":
			_, _ = w.Write([]byte("signed by Debian"))
		case "/pool/main/h/hello/hello_2.10-3_amd64.deb":
			_, _ = w.Write([]byte("deb"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "debian", Format: "apt", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	for p, want := range map[string]string{"dists/bookworm/InRelease": "signed by Debian", "pool/main/h/hello/hello_2.10-3_amd64.deb": "deb"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/debian/"+p, nil, nil); r.Status != http.StatusOK || r.Body != want {
			t.Errorf("GET %s = %d %q, want the remote's", p, r.Status, r.Body)
		}
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/debian/hello.deb?distribution=bookworm", bytes.NewReader(deb(t, helloControl, "gz")), nil); r.Status < 400 {
		t.Errorf("PUT to a proxy = %d", r.Status)
	}
	repos := "/api/v1beta/organizations/default/repositories"
	if r := env.Do(t, http.MethodPost, repos, strings.NewReader(`{"name": "all", "format": "apt", "type": "group", "members": ["debian"]}`), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "offers no group") {
		t.Errorf("an APT group = %d %s, want 400", r.Status, r.Body)
	}
	// The quick start creates the hosted repository and the proxy only, and says so.
	form := strings.NewReader("format=apt&blob_store=default")
	if r := env.Do(t, http.MethodPost, "/admin/default/starter", form, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}); r.Status != http.StatusSeeOther || !strings.HasPrefix(r.Header.Get("Set-Cookie"), "alvenia_done=pair;") {
		t.Fatalf("quick start = %d %q %s", r.Status, r.Header.Get("Set-Cookie"), r.Body)
	}
	for name, want := range map[string]bool{"apt-hosted": true, "apt-proxy": true, "apt-all": false} {
		if _, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, name); (err == nil) != want {
			t.Errorf("%s after the quick start: %v, want it created %v", name, err, want)
		}
	}
}

func TestAListReadByItsDigestIsTheOneItsReleaseListed(t *testing.T) {
	env := newHosted(t)
	if r := put(t, env, "hello.deb?distribution=bookworm", deb(t, helloControl, "gz")); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	before := get(t, env, "dists/bookworm/main/binary-amd64/Packages")
	sum := sha256.Sum256([]byte(before))
	byHash := "dists/bookworm/main/binary-amd64/by-hash/SHA256/" + hex.EncodeToString(sum[:])
	if got := get(t, env, byHash); got != before {
		t.Fatalf("by-hash = %q, want the list", got)
	}
	// A package arrives between the client's Release and its list: the list of that Release is still served.
	if r := put(t, env, "tools.deb?distribution=bookworm", deb(t, controlOfPackage("tools", "1.0", "amd64"), "gz")); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if now := get(t, env, "dists/bookworm/main/binary-amd64/Packages"); !strings.Contains(now, "Package: tools") {
		t.Fatalf("the list does not show the new package:\n%s", now)
	}
	if got := get(t, env, byHash); got != before {
		t.Errorf("by-hash after a new package = %q, want the list its Release listed", got)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/apt/dists/bookworm/main/binary-amd64/by-hash/SHA256/"+strings.Repeat("0", 64), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an unknown digest = %d, want 404", r.Status)
	}
}
