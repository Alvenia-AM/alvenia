// SPDX-License-Identifier: EUPL-1.2

package yum

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// tagValue is a header entry to write: a string, a list of strings or of int32.
type tagValue struct {
	tag   uint32
	value any
}

// u32 is n as a header writes it, n being a small length of a test.
func u32(
	n int,
) uint32 {
	if n < 0 || n > math.MaxUint32 {
		panic(fmt.Sprintf("a header length of %d", n))
	}
	return uint32(n)
}

// headerBytes encodes entries as an RPM header structure.
func headerBytes(
	entries []tagValue,
) []byte {
	var index, store bytes.Buffer
	for _, e := range entries {
		var kind, count uint32
		offset := u32(store.Len())
		switch v := e.value.(type) {
		case string:
			kind, count = typeString, 1
			store.WriteString(v + "\x00")
		case []string:
			kind, count = typeStringArray, u32(len(v))
			for _, s := range v {
				store.WriteString(s + "\x00")
			}
		case []int32:
			for store.Len()%4 != 0 {
				store.WriteByte(0)
			}
			offset = u32(store.Len())
			kind, count = typeInt32, u32(len(v))
			for _, n := range v {
				_ = binary.Write(&store, binary.BigEndian, n)
			}
		case []int64:
			for store.Len()%8 != 0 {
				store.WriteByte(0)
			}
			offset = u32(store.Len())
			kind, count = typeInt64, u32(len(v))
			for _, n := range v {
				_ = binary.Write(&store, binary.BigEndian, n)
			}
		}
		_ = binary.Write(&index, binary.BigEndian, []uint32{e.tag, kind, offset, count})
	}
	var b bytes.Buffer
	b.Write([]byte{0x8e, 0xad, 0xe8, 0x01, 0, 0, 0, 0})
	_ = binary.Write(&b, binary.BigEndian, []uint32{u32(len(entries)), u32(store.Len())})
	b.Write(index.Bytes())
	b.Write(store.Bytes())
	return b.Bytes()
}

// rpmOf builds an RPM package of the given header entries, its signature header giving a size and the payload's
// size as rpmbuild writes them.
func rpmOf(
	entries ...tagValue,
) []byte {
	return rpmSigned([]tagValue{{tag: 1000, value: []int32{42}}, {tag: sigTagPayloadSize, value: []int32{5678}}}, entries...)
}

// rpmSigned builds an RPM package: a lead, the signature header, padded to 8 bytes, the header, then a payload.
func rpmSigned(
	signature []tagValue,
	entries ...tagValue,
) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xed, 0xab, 0xee, 0xdb})
	b.Write(make([]byte, 92))
	b.Write(headerBytes(signature))
	for b.Len()%8 != 0 {
		b.WriteByte(0)
	}
	b.Write(headerBytes(entries))
	b.WriteString("payload")
	return b.Bytes()
}

// hello is a binary package as rpmbuild writes its header.
func hello(
	name string,
	epoch []int32,
) []byte {
	entries := []tagValue{
		{tagName, name}, {tagVersion, "1.0"}, {tagRelease, "1"}, {tagArch, "x86_64"},
		{tagSummary, "Says hello"}, {tagDescription, "Says <hello> & more."}, {tagLicense, "MIT"},
		{tagSourceRPM, name + "-1.0-1.src.rpm"}, {tagBuildTime, []int32{1700000000}}, {tagSize, []int32{1234}},
		{tagProvideName, []string{name, name + "(x86-64)"}}, {tagProvideFlags, []int32{senseEqual, senseEqual}}, {tagProvideVersion, []string{"1.0-1", "1.0-1"}},
		{tagRequireName, []string{"rpmlib(CompressedFileNames)", "bash", "glibc"}},
		{tagRequireFlags, []int32{senseLess | senseEqual, 1 << 9, senseGreater | senseEqual}}, {tagRequireVersion, []string{"3.0.4-1", "", "2:2.34-1"}},
		{tagDirNames, []string{"/usr/bin/", "/usr/share/doc/" + name + "/", "/usr/share/doc/"}},
		{tagDirIndexes, []int32{0, 1, 2}}, {tagBaseNames, []string{name, "README", name}},
		{tagFileModes, []int32{0o100755, 0o100644, 0o040755}},
	}
	if epoch != nil {
		entries = append(entries, tagValue{tagEpoch, epoch})
	}
	return rpmOf(entries...)
}

// newHosted serves a hosted Yum repository "rpms", created through the API so it gets its signing key.
func newHosted(
	t *testing.T,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories", strings.NewReader(`{"name": "rpms", "format": "yum", "type": "hosted", "blob_store": "default"}`), http.Header{"Content-Type": {"application/json"}})
	if r.Status != http.StatusCreated {
		t.Fatalf("create = %d %s", r.Status, r.Body)
	}
	return env
}

func get(
	t *testing.T,
	env *coretest.Env,
	path string,
) string {
	t.Helper()
	r := env.Do(t, http.MethodGet, "/repository/default/rpms/"+path, nil, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, r.Status, r.Body)
	}
	return r.Body
}

func gunzip(
	t *testing.T,
	data string,
) string {
	t.Helper()
	z, err := gzip.NewReader(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestOnlyTheMetadataIsMutable(t *testing.T) {
	var f Format
	if !f.Mutable("repodata/repomd.xml") || f.Mutable("Packages/h/hello-1.0-1.x86_64.rpm") {
		t.Error("Mutable must hold for repodata/ only")
	}
}

func TestAPackageIsListedInSignedMetadata(t *testing.T) {
	env := newHosted(t)
	pkg := hello("hello", nil)
	r := env.Do(t, http.MethodPut, "/repository/default/rpms/hello.rpm", bytes.NewReader(pkg), nil)
	if r.Status != http.StatusCreated || r.Header.Get("Location") != "Packages/h/hello-1.0-1.x86_64.rpm" {
		t.Fatalf("PUT = %d %s, location %q", r.Status, r.Body, r.Header.Get("Location"))
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/rpms/Packages/z/Zed-1.0-1.x86_64.rpm", bytes.NewReader(hello("Zed", []int32{2})), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT at its path = %d %s", r.Status, r.Body)
	}
	repomd := get(t, env, "repodata/repomd.xml")
	for _, kind := range metadataKinds {
		gz := get(t, env, listedIn(t, repomd, kind))
		gzSum, openSum := sha256.Sum256([]byte(gz)), sha256.Sum256([]byte(gunzip(t, gz)))
		if !strings.Contains(repomd, `<data type="`+kind+`"><checksum type="sha256">`+hex.EncodeToString(gzSum[:])+`</checksum><open-checksum type="sha256">`+hex.EncodeToString(openSum[:])+"</open-checksum>") {
			t.Errorf("repomd.xml does not list %s as served:\n%s", kind, repomd)
		}
	}
	primary := gunzip(t, get(t, env, listedIn(t, repomd, "primary")))
	sum := sha256.Sum256(pkg)
	for _, want := range []string{
		`packages="2"`,
		`<name>hello</name><arch>x86_64</arch><version epoch="0" ver="1.0" rel="1"/><checksum type="sha256" pkgid="YES">` + hex.EncodeToString(sum[:]) + "</checksum>",
		"<description>Says &lt;hello&gt; &amp; more.</description>",
		`<size package="` + fmt.Sprint(len(pkg)) + `" installed="1234" archive="5678"/><location href="Packages/h/hello-1.0-1.x86_64.rpm"/>`,
		`<rpm:entry name="hello" flags="EQ" epoch="0" ver="1.0" rel="1"/>`,
		`<rpm:requires><rpm:entry name="bash" pre="1"/><rpm:entry name="glibc" flags="GE" epoch="2" ver="2.34" rel="1"/></rpm:requires>`,
		"<file>/usr/bin/hello</file>",
		`<version epoch="2" ver="1.0" rel="1"/>`,
	} {
		if !strings.Contains(primary, want) {
			t.Errorf("primary.xml lacks %s:\n%s", want, primary)
		}
	}
	if strings.Contains(primary, "rpmlib(") || strings.Contains(primary, "README") {
		t.Error("primary.xml lists an rpmlib requirement or a file of no dependency")
	}
	filelists := gunzip(t, get(t, env, listedIn(t, repomd, "filelists")))
	if !strings.Contains(filelists, "<file>/usr/share/doc/hello/README</file>") || !strings.Contains(filelists, `<file type="dir">/usr/share/doc/hello</file>`) {
		t.Errorf("filelists.xml =\n%s", filelists)
	}
	if !strings.Contains(gunzip(t, get(t, env, listedIn(t, repomd, "other"))), `name="hello" arch="x86_64"`) {
		t.Error("other.xml lists no package")
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(get(t, env, "public.key")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckArmoredDetachedSignature(ring, strings.NewReader(repomd), strings.NewReader(get(t, env, "repodata/repomd.xml.asc")), nil); err != nil {
		t.Errorf("repomd.xml.asc: %v", err)
	}
	// The digest of the listed primary, under the name of another kind, names no file repomd.xml lists.
	otherKind := strings.Replace(listedIn(t, repomd, "primary"), "-primary.", "-other.", 1)
	for _, p := range []string{"repodata/updateinfo.xml.gz", "repodata/primary.xml.gz", "repodata/" + strings.Repeat("0", 64) + "-primary.xml.gz", otherKind} {
		if r := env.Do(t, http.MethodGet, "/repository/default/rpms/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s, which repomd.xml does not list = %d, want 404", p, r.Status)
		}
	}
	if r := env.Do(t, http.MethodHead, "/repository/default/rpms/repodata/repomd.xml.asc", nil, nil); r.Status != http.StatusOK || r.Body != "" {
		t.Errorf("HEAD repomd.xml.asc = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/rpms/Packages/h/hello-1.0-1.x86_64.rpm", nil, nil); r.Body != string(pkg) {
		t.Errorf("GET the package = %d", r.Status)
	}
}

// listedIn is the path of the file of kind that repomd lists.
func listedIn(
	t *testing.T,
	repomd string,
	kind string,
) string {
	t.Helper()
	m := regexp.MustCompile(`<location href="(repodata/[0-9a-f]{64}-` + kind + `\.xml\.gz)"/>`).FindStringSubmatch(repomd)
	if m == nil {
		t.Fatalf("repomd.xml lists no %s:\n%s", kind, repomd)
	}
	return m[1]
}

func TestTheFilesOfARepomdAreServedEvenOnceAPackageArrives(t *testing.T) {
	env := newHosted(t)
	// An empty repository dates from the epoch.
	if repomd := get(t, env, "repodata/repomd.xml"); !strings.Contains(repomd, "<revision>0</revision>") || !strings.Contains(gunzip(t, get(t, env, listedIn(t, repomd, "primary"))), `packages="0"`) {
		t.Errorf("an empty repository's metadata =\n%s", repomd)
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/rpms/hello.rpm", bytes.NewReader(hello("hello", nil)), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	repomd := get(t, env, "repodata/repomd.xml")
	before := gunzip(t, get(t, env, listedIn(t, repomd, "primary")))
	// A package arrives between the client's repomd.xml and its primary: the primary of that repomd.xml is served.
	if r := env.Do(t, http.MethodPut, "/repository/default/rpms/zed.rpm", bytes.NewReader(hello("zed", nil)), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if got := gunzip(t, get(t, env, listedIn(t, repomd, "primary"))); got != before {
		t.Errorf("the primary of the former repomd.xml =\n%s\nwant\n%s", got, before)
	}
	if now := get(t, env, "repodata/repomd.xml"); now == repomd || !strings.Contains(gunzip(t, get(t, env, listedIn(t, now, "primary"))), "<name>zed</name>") {
		t.Error("the new repomd.xml does not list the new package")
	}
}

func TestALargePackageGivesItsSizeIn64Bits(t *testing.T) {
	pkg, err := readRPM(bytes.NewReader(rpmOf(
		tagValue{tagName, "big"}, tagValue{tagVersion, "1"}, tagValue{tagRelease, "1"}, tagValue{tagArch, "x86_64"},
		tagValue{tagSourceRPM, "big-1-1.src.rpm"}, tagValue{tagSize, []int32{-1}}, tagValue{tagLongSize, []int64{5 << 30}},
	)))
	if err != nil || pkg.Installed != 5<<30 {
		t.Errorf("installed size = %d, %v; want 5 GiB from LONGSIZE", pkg.Installed, err)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewBinaryPackage(t *testing.T) {
	env := newHosted(t)
	if r := env.Do(t, http.MethodPut, "/repository/default/rpms/hello.rpm", bytes.NewReader(hello("hello", nil)), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	source := rpmOf(tagValue{tagName, "hello"}, tagValue{tagVersion, "1.0"}, tagValue{tagRelease, "1"}, tagValue{tagArch, "x86_64"})
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":          {"hello.rpm", hello("hello", nil), "already exists"},
		"not .rpm":       {"hello.deb", hello("hello", nil), "not an .rpm"},
		"no lead":        {"x.rpm", []byte("plain"), "not an RPM package"},
		"no header":      {"x.rpm", append([]byte{0xed, 0xab, 0xee, 0xdb}, make([]byte, 92)...), "not an RPM package"},
		"source package": {"x.rpm", source, "source RPM"},
		"bad name":       {"x.rpm", hello("a/b", nil), "invalid name"},
		"elsewhere":      {"Packages/x/hello.rpm", hello("other", nil), "goes to Packages/o/other-1.0-1.x86_64.rpm"},
	} {
		if r := env.Do(t, http.MethodPut, "/repository/default/rpms/"+c.path, bytes.NewReader(c.body), nil); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

func TestAProxyPassesItsRemoteOnAndOffersNoGroup(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repodata/repomd.xml" {
			_, _ = w.Write([]byte("<repomd/>"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "rocky", Format: "yum", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	if r := env.Do(t, http.MethodGet, "/repository/default/rocky/repodata/repomd.xml", nil, nil); r.Status != http.StatusOK || r.Body != "<repomd/>" {
		t.Errorf("GET repomd.xml = %d %q, want the remote's", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories", strings.NewReader(`{"name": "all", "format": "yum", "type": "group", "members": ["rocky"]}`), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a Yum group = %d %s, want 400", r.Status, r.Body)
	}
}

func TestAnEntryPointingOutsideItsHeaderReadsNothing(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{0x8e, 0xad, 0xe8, 0x01, 0, 0, 0, 0})
	_ = binary.Write(&b, binary.BigEndian, []uint32{2, 6})
	_ = binary.Write(&b, binary.BigEndian, []uint32{tagName, typeString, 0xfffffff0, 1})
	_ = binary.Write(&b, binary.BigEndian, []uint32{tagSize, typeInt32, 0, 0x40000000})
	b.WriteString("x\x00\x00\x00\x00\x00")
	h, _, err := readHeader(&b)
	if err != nil {
		t.Fatal(err)
	}
	if name, sizes := h.text(tagName), h.ints(tagSize); name != "" || sizes != nil {
		t.Errorf("entries outside the data = %q, %v; want nothing", name, sizes)
	}
}

func TestAnEntryClaimingBillionsOfValuesReadsAtMostMaxItems(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{0x8e, 0xad, 0xe8, 0x01, 0, 0, 0, 0})
	_ = binary.Write(&b, binary.BigEndian, []uint32{1, 2 << 20})
	_ = binary.Write(&b, binary.BigEndian, []uint32{tagBaseNames, typeStringArray, 0, 0xffffffff})
	b.Write(make([]byte, 2<<20))
	h, _, err := readHeader(&b)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(h.strings(tagBaseNames)); n != maxItems {
		t.Errorf("%d strings read, want maxItems, %d", n, maxItems)
	}
}

func TestThePayloadSizeComesFromTheSignatureHeaderItsLongTagFrom4GiB(t *testing.T) {
	long := int64(5 << 30)
	for name, c := range map[string]struct {
		signature []tagValue
		want      int64
	}{
		"32 bits": {[]tagValue{{tag: sigTagPayloadSize, value: []int32{5678}}}, 5678},
		"64 bits": {[]tagValue{{tag: sigTagLongArchiveSize, value: []int64{long}}}, long},
		"none":    {[]tagValue{{tag: 1000, value: []int32{42}}}, 0},
	} {
		pkg := rpmSigned(c.signature, tagValue{tagName, "hello"}, tagValue{tagVersion, "1.0"}, tagValue{tagRelease, "1"},
			tagValue{tagArch, "x86_64"}, tagValue{tagSourceRPM, "hello-1.0-1.src.rpm"})
		p, err := readRPM(bytes.NewReader(pkg))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.Archive != c.want {
			t.Errorf("%s: archive size %d, want %d", name, p.Archive, c.want)
		}
	}
}
