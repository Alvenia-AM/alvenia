// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

// xetUpload is a file as a Xet client uploads it: one xorb of its chunks, and the shard describing it.
type xetUpload struct {
	content []byte
	xorb    []byte
	xorbID  xet.Hash
	file    xet.Hash
	shard   []byte
}

// newXetUpload chunks content into parts; when verified is set, the shard carries the verification hashes.
func newXetUpload(
	t *testing.T,
	parts [][]byte,
	verified bool,
) xetUpload {
	t.Helper()
	var buf bytes.Buffer
	id, written, err := xet.WriteXorb(&buf, parts, xet.SchemeLZ4)
	if err != nil {
		t.Fatal(err)
	}
	u := xetUpload{content: bytes.Join(parts, nil), xorb: buf.Bytes(), xorbID: id}
	chunks := make([]xet.Chunk, len(written))
	hashes := make([]xet.Hash, len(written))
	info := xet.XorbInfo{Hash: id}
	// count is the chunks as a term counts them, in 32 bits, counted rather than converted from len(written).
	var unpacked, count uint32
	for i, c := range written {
		chunks[i] = xet.Chunk{Hash: c.Hash, Size: uint64(c.Size)}
		hashes[i] = c.Hash
		info.Chunks = append(info.Chunks, xet.XorbChunkInfo{Hash: c.Hash, Offset: unpacked, Size: c.Size})
		unpacked += c.Size
		info.Size += c.Length
		count++
	}
	u.file = xet.FileHash(chunks)
	f := xet.FileInfo{Hash: u.file, Terms: []xet.Term{{Xorb: id, Start: 0, End: count, Size: unpacked}}}
	if verified {
		f.Verification = []xet.Hash{xet.VerificationHash(hashes)}
	}
	var shard bytes.Buffer
	if err := xet.WriteShard(&shard, xet.Shard{Files: []xet.FileInfo{f}, Xorbs: []xet.XorbInfo{info}}); err != nil {
		t.Fatal(err)
	}
	u.shard = shard.Bytes()
	return u
}

// sources holds, for each test running, the generator random draws from.
var sources sync.Map

// random returns n bytes drawn from a generator seeded by the test's name and started again with each run of
// the test: the same bytes every run, so that a failure reproduces.
func random(
	t *testing.T,
	n int,
) []byte {
	t.Helper()
	src, ok := sources.Load(t.Name())
	if !ok {
		src = rand.NewChaCha8(sha256.Sum256([]byte(t.Name())))
		sources.Store(t.Name(), src)
		t.Cleanup(func() {
			sources.Delete(t.Name())
		})
	}
	b := make([]byte, n)
	// A ChaCha8 reads without error.
	_, _ = src.(*rand.ChaCha8).Read(b)
	return b
}

// xetService asks the repository at base for a Xet token of project at rev, and returns the service's address
// relative to the server, and the token.
func xetService(
	t *testing.T,
	env *coretest.Env,
	base string,
	project string,
	rev string,
	write bool,
) (string, string) {
	t.Helper()
	kind := "read"
	if write {
		kind = "write"
	}
	r := env.Do(t, http.MethodGet, base+"/api/models/"+project+"/xet-"+kind+"-token/"+rev, nil, nil)
	cas, err := url.Parse(r.Header.Get("X-Xet-Cas-Url"))
	if r.Status != http.StatusOK || err != nil || r.Header.Get("X-Xet-Access-Token") == "" {
		t.Fatalf("Xet %s token = %d %v", kind, r.Status, r.Header)
	}
	if r.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Xet %s token answered with Cache-Control %q, want no-store: no cache keeps a token", kind, r.Header.Get("Cache-Control"))
	}
	return cas.Path, r.Header.Get("X-Xet-Access-Token")
}

// asToken sends a request with token alone, as the Xet client does to the service.
func asToken(
	t *testing.T,
	env *coretest.Env,
	method string,
	path string,
	body []byte,
	token string,
	header http.Header,
) coretest.Response {
	t.Helper()
	user := env.User
	env.User = ""
	defer func() {
		env.User = user
	}()
	if header == nil {
		header = http.Header{}
	}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	return env.Do(t, method, path, bytes.NewReader(body), header)
}

// pushXet uploads u through the Xet service of the repository at base, then commits it as path of project.
func pushXet(
	t *testing.T,
	env *coretest.Env,
	base string,
	project string,
	path string,
	u xetUpload,
) string {
	t.Helper()
	cas, token := xetService(t, env, base, project, "main", true)
	if r := asToken(t, env, http.MethodPost, cas+"/v1/xorbs/default/"+u.xorbID.String(), u.xorb, token, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, `"was_inserted":true`) {
		t.Fatalf("xorb upload = %d %s", r.Status, r.Body)
	}
	if r := asToken(t, env, http.MethodPost, cas+"/v1/shards", u.shard, token, nil); r.Status != http.StatusOK {
		t.Fatalf("shard upload = %d %s", r.Status, r.Body)
	}
	return commitOid(t, commitLines(t, env, base, project, "main",
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": path, "algo": "sha256", "oid": sum(string(u.content)), "size": len(u.content)}}))
}

// rebuild downloads a file as a Xet client does from a reconstruction: each term's range at its signed address,
// without credentials, its chunks decompressed; it returns the bytes from the offset into the first range.
func rebuild(
	t *testing.T,
	env *coretest.Env,
	body string,
) []byte {
	t.Helper()
	var rec reconstruction
	if err := json.Unmarshal([]byte(body), &rec); err != nil {
		t.Fatalf("reconstruction %s: %v", body, err)
	}
	var out bytes.Buffer
	for _, term := range rec.Terms {
		fetch := rec.Xorbs[term.Hash][0]
		address, err := url.Parse(fetch.URL)
		if err != nil {
			t.Fatal(err)
		}
		rg := fetch.Ranges[0]
		r := asToken(t, env, http.MethodGet, address.RequestURI(), nil, "", http.Header{"Range": {"bytes=" + strconv.FormatInt(rg.Bytes.Start, 10) + "-" + strconv.FormatInt(rg.Bytes.End, 10)}})
		if r.Status != http.StatusPartialContent {
			t.Fatalf("a range at its signed address = %d %s", r.Status, r.Body)
		}
		if err := xet.DecodeChunks(strings.NewReader(r.Body), &out, int(rg.Chunks.End-rg.Chunks.Start)); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()[rec.Offset:]
}

func TestAXetUploadIsCommittedAndRebuiltAsTheSpecificationHasIt(t *testing.T) {
	env := newHosted(t)
	u := newXetUpload(t, [][]byte{random(t, 70000), random(t, 90000), random(t, 50000)}, true)
	rev := pushXet(t, env, hostedBase, "acme/llm", "model.safetensors", u)

	head := env.Do(t, http.MethodHead, hostedBase+"/acme/llm/resolve/main/model.safetensors", nil, nil)
	link := `<` + env.URL + hostedBase + `/api/models/acme/llm/xet-read-token/` + rev + `>; rel="xet-auth"`
	if head.Header.Get("X-Xet-Hash") != u.file.String() || head.Header.Get("Link") != link || head.Header.Get("X-Linked-Etag") != `"`+sum(string(u.content))+`"` {
		t.Errorf("HEAD of a Xet file = %v, want its Xet hash and %s", head.Header, link)
	}
	if got := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/main/model.safetensors", nil, nil); got.Body != string(u.content) {
		t.Errorf("GET of a Xet file, rebuilt by the server = %d bytes, want %d", len(got.Body), len(u.content))
	}

	cas, token := xetService(t, env, hostedBase, "acme/llm", rev, false)
	v2 := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+u.file.String(), nil, token, nil)
	if got := rebuild(t, env, v2.Body); !bytes.Equal(got, u.content) {
		t.Errorf("file rebuilt from the v2 reconstruction = %d bytes, want the %d uploaded", len(got), len(u.content))
	}
	v1 := asToken(t, env, http.MethodGet, cas+"/v1/reconstructions/"+u.file.String(), nil, token, nil)
	if !strings.Contains(v1.Body, `"fetch_info"`) || !strings.Contains(v1.Body, `"url_range"`) {
		t.Errorf("v1 reconstruction = %s", v1.Body)
	}
	// A range from inside the second chunk: its terms, and the offset into the first.
	start := int64(70000 + 100)
	ranged := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+u.file.String(), nil, token, http.Header{"Range": {"bytes=" + strconv.FormatInt(start, 10) + "-"}})
	if got := rebuild(t, env, ranged.Body); !bytes.Equal(got, u.content[start:]) {
		t.Errorf("a ranged reconstruction rebuilds %d bytes, want the %d from %d", len(got), len(u.content)-int(start), start)
	}
	past := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+u.file.String(), nil, token, http.Header{"Range": {"bytes=999999999-"}})
	if past.Status != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("a range past the file = %d, want 416", past.Status)
	}
	if r := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+u.file.String(), nil, "", nil); r.Status != http.StatusUnauthorized {
		t.Errorf("a reconstruction without a token = %d, want 401", r.Status)
	}
	if r := asToken(t, env, http.MethodPost, cas+"/v1/xorbs/default/"+u.xorbID.String(), u.xorb, token, nil); r.Status != http.StatusForbidden {
		t.Errorf("an upload with a reading token = %d, want 403", r.Status)
	}
}

func TestAShardNamingChunksWithoutTheirVerificationOrAXorbNotUploadedIsRefused(t *testing.T) {
	env := newHosted(t)
	cas, token := xetService(t, env, hostedBase, "acme/llm", "main", true)
	u := newXetUpload(t, [][]byte{random(t, 70000)}, false)
	if r := asToken(t, env, http.MethodPost, cas+"/v1/shards", u.shard, token, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a shard of a xorb never uploaded = %d %s, want 400", r.Status, r.Body)
	}
	if r := asToken(t, env, http.MethodPost, cas+"/v1/xorbs/default/"+u.xorbID.String(), u.xorb, token, nil); r.Status != http.StatusOK {
		t.Fatalf("xorb upload = %d %s", r.Status, r.Body)
	}
	if r := asToken(t, env, http.MethodPost, cas+"/v1/shards", u.shard, token, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a shard without verification hashes = %d %s, want 400", r.Status, r.Body)
	}
	other := newXetUpload(t, [][]byte{random(t, 1000)}, true)
	if r := asToken(t, env, http.MethodPost, cas+"/v1/xorbs/default/"+other.xorbID.String(), u.xorb, token, nil); r.Status != http.StatusBadRequest {
		t.Errorf("a xorb under another hash = %d %s, want 400", r.Status, r.Body)
	}
}

// eligibleChunk is data whose chunk hash takes part in deduplication, found by trying.
func eligibleChunk(
	t *testing.T,
) []byte {
	t.Helper()
	for range 100000 {
		data := random(t, 64)
		if xet.Eligible(xet.ChunkHash(data)) {
			return data
		}
	}
	t.Fatal("no eligible chunk found")
	return nil
}

func TestDeduplicationAndRangesReachOnlyWhatTheCallerMayRead(t *testing.T) {
	env := newHosted(t)
	eligible := eligibleChunk(t)
	u := newXetUpload(t, [][]byte{random(t, 5000), eligible}, true)
	pushXet(t, env, hostedBase, "acme/llm", "w.bin", u)
	cas, token := xetService(t, env, hostedBase, "acme/llm", "main", false)
	for _, chunk := range [][]byte{eligible, u.content[:5000]} {
		r := asToken(t, env, http.MethodGet, cas+"/v1/chunks/default-merkledb/"+xet.ChunkHash(chunk).String(), nil, token, nil)
		shard, err := xet.ReadShard([]byte(r.Body))
		if r.Status != http.StatusOK || err != nil || len(shard.Xorbs) != 1 || shard.Xorbs[0].Hash != u.xorbID || !shard.Expiry.After(time.Now()) {
			t.Fatalf("deduplication of an eligible or first chunk = %d, %v", r.Status, err)
		}
		// The client finds its chunk by its keyed hash; the raw hashes never leave the server.
		found := false
		for _, c := range shard.Xorbs[0].Chunks {
			found = found || c.Hash == xet.HMAC(xet.ChunkHash(chunk), shard.Key)
			if c.Hash == xet.ChunkHash(chunk) {
				t.Error("a raw chunk hash was sent")
			}
		}
		if !found || shard.Key == (xet.Hash{}) {
			t.Errorf("the chunk asked is not in the shard under its keyed hash")
		}
	}

	// Another repository of the same blob store, whose reader may not read the first.
	env.Repository(t, meta.Repository{Name: "other", Format: "huggingface", Type: meta.Hosted, AnonymousRead: true})
	user := env.User
	env.User = ""
	otherCas, anonymous := xetService(t, env, "/repository/default/other", "acme/x", "main", false)
	env.User = user
	if r := asToken(t, env, http.MethodGet, otherCas+"/v1/chunks/default-merkledb/"+xet.ChunkHash(eligible).String(), nil, anonymous, nil); r.Status != http.StatusNotFound {
		t.Errorf("deduplication against a repository the caller may not read = %d, want 404", r.Status)
	}
	if r := asToken(t, env, http.MethodGet, otherCas+"/v2/reconstructions/"+u.file.String(), nil, anonymous, nil); r.Status != http.StatusNotFound {
		t.Errorf("reconstruction of a file of another repository = %d, want 404", r.Status)
	}

	// A signed address reads its own range: the signature of another does not take it.
	v2 := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+u.file.String(), nil, token, nil)
	var rec reconstruction
	if err := json.Unmarshal([]byte(v2.Body), &rec); err != nil {
		t.Fatal(err)
	}
	signed, err := url.Parse(rec.Xorbs[u.xorbID.String()][0].URL)
	if err != nil {
		t.Fatal(err)
	}
	widened := strings.Replace(signed.Path, "/"+strconv.FormatInt(rec.Xorbs[u.xorbID.String()][0].Ranges[0].Bytes.Start, 10)+"-", "/1-", 1) + "?" + signed.RawQuery
	if r := asToken(t, env, http.MethodGet, widened, nil, "", nil); r.Status != http.StatusUnauthorized {
		t.Errorf("a signature read for another range = %d, want 401", r.Status)
	}
}
