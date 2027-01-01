// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

const hubSHA = "0123456789abcdef0123456789abcdef01234567"

// fakeHub serves a model, acme/llm, as the Hub does: a small file whole, and a Xet file whose chunks are the
// last two of a xorb of three, read from two signed ranges asked at once.
type fakeHub struct {
	srv     *httptest.Server
	content []byte
	file    xet.Hash
	down    atomic.Bool
	// lie lists the model's SHA-256 as another's.
	lie bool
	// elsewhere links the tree's next page on another host; inverted reads the model's chunks backwards.
	elsewhere, inverted bool
	mu                  sync.Mutex
	hits                map[string]int
	xorbs               int
}

func newFakeHub(
	t *testing.T,
) *fakeHub {
	t.Helper()
	parts := [][]byte{random(t, 3000), random(t, 70000), random(t, 40000)}
	var buf bytes.Buffer
	xorbID, written, err := xet.WriteXorb(&buf, parts, xet.SchemeLZ4)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHub{content: append(append([]byte(nil), parts[1]...), parts[2]...), hits: map[string]int{}}
	h.file = xet.FileHash([]xet.Chunk{{Hash: written[1].Hash, Size: uint64(written[1].Size)}, {Hash: written[2].Hash, Size: uint64(written[2].Size)}})
	xorb := buf.Bytes()
	// bytesOf is the byte range, end included, of the chunks from to to, end excluded.
	bytesOf := func(from, to int) (int, int) {
		return int(written[from].Offset), int(written[to-1].Offset + written[to-1].Length - 1)
	}
	span := func(from, to int) string {
		start, end := bytesOf(from, to)
		return fmt.Sprintf("%d-%d", start, end)
	}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.hits[r.URL.Path]++
		h.mu.Unlock()
		if h.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/models/acme/llm/refs":
			_, _ = fmt.Fprintf(w, `{"branches":[{"name":"main","ref":"refs/heads/main","targetCommit":%q}],"tags":[],"converts":[]}`, hubSHA)
		case "/acme/llm/resolve/" + hubSHA + "/broken.txt":
			http.Error(w, "broken", http.StatusInternalServerError)
		case "/api/models/acme/llm/revision/main", "/api/models/acme/llm/revision/" + hubSHA, "/api/models/acme/llm/revision/refs/pr/1":
			_, _ = fmt.Fprintf(w, `{"id":"acme/llm","sha":%q,"pipeline_tag":"text-generation","siblings":[{"rfilename":"config.json"},{"rfilename":"model.bin"}]}`, hubSHA)
		case "/api/models/acme/llm/tree/" + hubSHA:
			if r.URL.Query().Get("cursor") == "" {
				if r.URL.Query().Get("recursive") != "true" {
					t.Errorf("the tree asked without recursion: %s", r.URL)
				}
				next := h.srv.URL
				if h.elsewhere {
					next = "http://elsewhere.example"
				}
				w.Header().Set("Link", "<"+next+r.URL.Path+`?recursive=true&cursor=2>; rel="next"`)
				_, _ = fmt.Fprint(w, `[{"type":"file","oid":"1111","size":2,"path":"config.json"},{"type":"file","oid":"3333","size":6,"path":"broken.txt"}]`)
				return
			}
			oid := sum(string(h.content))
			if h.lie {
				oid = sum("another")
			}
			_, _ = fmt.Fprintf(w, `[{"type":"file","oid":"2222","size":%d,"path":"model.bin","lfs":{"oid":%q,"size":%d,"pointerSize":134},"xetHash":%q}]`,
				len(h.content), oid, len(h.content), h.file.String())
		case "/acme/llm/resolve/" + hubSHA + "/config.json":
			_, _ = fmt.Fprint(w, "{}")
		case "/api/models/acme/llm/xet-read-token/" + hubSHA:
			w.Header().Set("X-Xet-Cas-Url", h.srv.URL+"/cas")
			w.Header().Set("X-Xet-Access-Token", "hub-token")
			w.Header().Set("X-Xet-Token-Expiration", "9999999999")
		case "/cas/v2/reconstructions/" + h.file.String():
			if r.Header.Get("Authorization") != "Bearer hub-token" {
				http.Error(w, "token", http.StatusUnauthorized)
				return
			}
			chunks := `{"start":1,"end":3}`
			if h.inverted {
				chunks = `{"start":3,"end":1}`
			}
			_, _ = fmt.Fprintf(w, `{"offset_into_first_range":0,"terms":[{"hash":%q,"unpacked_length":%d,"range":`+chunks+`}],
				"xorbs":{%q:[{"url":%q,"ranges":[{"chunks":{"start":0,"end":1},"bytes":{"start":%d,"end":%d}},{"chunks":{"start":1,"end":3},"bytes":{"start":%d,"end":%d}}]}]}}`,
				xorbID.String(), len(h.content), xorbID.String(), h.srv.URL+"/xorbs/"+xorbID.String()+"?signed=1",
				written[0].Offset, written[0].Offset+written[0].Length-1, written[1].Offset, written[2].Offset+written[2].Length-1)
		case "/xorbs/" + xorbID.String():
			h.mu.Lock()
			h.xorbs++
			h.mu.Unlock()
			if r.Header.Get("Authorization") != "" || r.Header.Get("Range") != "bytes="+span(0, 1)+","+span(1, 3) {
				http.Error(w, "the signed ranges are asked at once, without credentials", http.StatusForbidden)
				return
			}
			mw := multipart.NewWriter(w)
			w.Header().Set("Content-Type", "multipart/byteranges; boundary="+mw.Boundary())
			w.WriteHeader(http.StatusPartialContent)
			for _, p := range [][2]int{{0, 1}, {1, 3}} {
				from, to := bytesOf(p[0], p[1])
				part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", from, to, len(xorb))}})
				if err != nil {
					t.Errorf("a part of the ranges: %v", err)
					return
				}
				_, _ = part.Write(xorb[from : to+1])
			}
			_ = mw.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeHub) count(
	path string,
) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hits[path]
}

func (h *fakeHub) xorbReads() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.xorbs
}

func newProxy(
	t *testing.T,
	hub *fakeHub,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "hub", Format: "huggingface", Type: meta.Proxy, RemoteURL: hub.srv.URL + "/"})
	return env
}

const proxyBase = "/repository/default/hub"

// TestAProxyServesTheHubsFilesWholeOrThroughXetAndKeepsThem runs its steps in order, each on what the ones before
// left the proxy holding.
func TestAProxyServesTheHubsFilesWholeOrThroughXetAndKeepsThem(t *testing.T) {
	hub := newFakeHub(t)
	env := newProxy(t, hub)
	t.Run("the remote's answers pass on as they are", func(t *testing.T) {
		info := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/revision/main", nil, nil)
		if !strings.Contains(info.Body, `"pipeline_tag":"text-generation"`) {
			t.Errorf("the remote's information on the revision = %s, want it as it is", info.Body)
		}
		tree := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/tree/main", nil, nil)
		if !strings.Contains(tree.Body, `"path":"config.json"`) || !strings.Contains(tree.Body, `"xetHash":"`+hub.file.String()+`"`) {
			t.Errorf("tree through the proxy = %s, want both pages", tree.Body)
		}
	})
	t.Run("a HEAD fetches nothing", func(t *testing.T) {
		head := env.Do(t, http.MethodHead, proxyBase+"/acme/llm/resolve/main/model.bin", nil, nil)
		if head.Header.Get("X-Xet-Hash") != hub.file.String() || head.Header.Get("X-Linked-Etag") != `"`+sum(string(hub.content))+`"` || hub.xorbReads() != 0 {
			t.Errorf("HEAD of a large file = %v, after %d xorb reads; want its hashes without fetching it", head.Header, hub.xorbReads())
		}
	})
	// The last step reads what this one keeps: it runs only if this one passed.
	if !t.Run("each file is fetched once", func(t *testing.T) {
		if got := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/main/config.json", nil, nil); got.Body != "{}" || got.Header.Get("X-Repo-Commit") != hubSHA {
			t.Errorf("a small file = %d %q %v", got.Status, got.Body, got.Header)
		}
		for range 2 {
			if got := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/main/model.bin", nil, nil); got.Body != string(hub.content) {
				t.Fatalf("a Xet file through the proxy = %d, %d bytes, want %d", got.Status, len(got.Body), len(hub.content))
			}
		}
		if hub.xorbReads() != 1 || hub.count("/acme/llm/resolve/"+hubSHA+"/config.json") != 1 {
			t.Errorf("the remote was read %d times for the xorb and %d for the small file, want once each", hub.xorbReads(), hub.count("/acme/llm/resolve/"+hubSHA+"/config.json"))
		}
	}) {
		return
	}
	t.Run("what the proxy keeps is served while the remote is down", func(t *testing.T) {
		hub.down.Store(true)
		if got := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/"+hubSHA+"/model.bin", nil, nil); got.Body != string(hub.content) {
			t.Errorf("a kept file while the remote is down = %d", got.Status)
		}
		assets, err := env.DB.AssetsUnder(t.Context(), mustRepo(t, env, "hub").ID, "models/acme/llm/")
		if err != nil || len(assets) != 2 {
			t.Errorf("the files kept as the proxy's assets = %d, %v; want both, for the pages", len(assets), err)
		}
	})
}

func mustRepo(
	t *testing.T,
	env *coretest.Env,
	name string,
) meta.Repository {
	t.Helper()
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestAXetClientOfAProxyGetsAFileItNeverFetchedBefore(t *testing.T) {
	hub := newFakeHub(t)
	env := newProxy(t, hub)
	cas, token := xetService(t, env, proxyBase, "acme/llm", hubSHA, false)
	r := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+hub.file.String(), nil, token, nil)
	if got := rebuild(t, env, r.Body); !bytes.Equal(got, hub.content) {
		t.Errorf("file rebuilt from the proxy's reconstruction = %d bytes, want %d", len(got), len(hub.content))
	}
	if unknown := asToken(t, env, http.MethodGet, cas+"/v2/reconstructions/"+xet.ChunkHash([]byte("x")).String(), nil, token, nil); unknown.Status != http.StatusNotFound {
		t.Errorf("reconstruction of a Xet hash the revision lacks = %d, want 404", unknown.Status)
	}
}

func TestAProxyRefusesAFileNotHashingToTheSHA256ItsRemoteLists(t *testing.T) {
	hub := newFakeHub(t)
	hub.lie = true
	env := newProxy(t, hub)
	if got := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/main/model.bin", nil, nil); got.Status != http.StatusBadGateway {
		t.Errorf("a file of another SHA-256 than listed = %d, want 502", got.Status)
	}
	if assets, err := env.DB.AssetsUnder(t.Context(), mustRepo(t, env, "hub").ID, "models/"); err != nil || len(assets) != 0 {
		t.Errorf("assets after a refused file = %d, %v; want none", len(assets), err)
	}
}

func TestAProxyFollowsTheRemoteOnlyWhereItLeadsWithinTheProtocol(t *testing.T) {
	t.Run("a next page on another host", func(t *testing.T) {
		hub := newFakeHub(t)
		hub.elsewhere = true
		env := newProxy(t, hub)
		if r := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/tree/main", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("a tree whose next page is on another host = %d %s, want 502", r.Status, r.Body)
		}
		if n := hub.count("/api/models/acme/llm/tree/" + hubSHA); n != 1 {
			t.Errorf("the remote's tree asked %d times, want its first page only", n)
		}
	})
	t.Run("a term reading its chunks backwards", func(t *testing.T) {
		hub := newFakeHub(t)
		hub.inverted = true
		env := newProxy(t, hub)
		if r := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/main/model.bin", nil, nil); r.Status != http.StatusBadGateway {
			t.Errorf("a file whose reconstruction reads its chunks backwards = %d, want 502", r.Status)
		}
		if n := hub.xorbReads(); n != 0 {
			t.Errorf("the xorb read %d times, want none", n)
		}
	})
}

func TestAGroupAnswersWithTheFirstRepositoryHoldingTheProject(t *testing.T) {
	hub := newFakeHub(t)
	env := newProxy(t, hub)
	hosted := env.Repository(t, meta.Repository{Name: "hf", Format: "huggingface", Type: meta.Hosted})
	group := env.Repository(t, meta.Repository{Name: "models", Format: "huggingface", Type: meta.Group})
	if err := env.DB.SetGroupMembers(t.Context(), group.ID, []int64{hosted.ID, mustRepo(t, env, "hub").ID}); err != nil {
		t.Fatal(err)
	}
	commitOid(t, commitLines(t, env, hostedBase, "acme/mine", "main", inline("a.txt", "mine")))
	for path, want := range map[string]string{"/acme/mine/resolve/main/a.txt": "mine", "/acme/llm/resolve/main/config.json": "{}"} {
		if got := env.Do(t, http.MethodGet, "/repository/default/models"+path, nil, nil); got.Body != want {
			t.Errorf("%s through the group = %d %q, want %q", path, got.Status, got.Body, want)
		}
	}
	var refs map[string]json.RawMessage
	if r := env.Do(t, http.MethodGet, "/repository/default/models/api/models/acme/mine/refs", nil, nil); json.Unmarshal([]byte(r.Body), &refs) != nil || !strings.Contains(string(refs["branches"]), `"main"`) {
		t.Errorf("refs through the group = %d %s", r.Status, r.Body)
	}
	if r := commitLines(t, env, "/repository/default/models", "acme/mine", "main", inline("b", "c")); r.Status != http.StatusMethodNotAllowed {
		t.Errorf("a commit to the group = %d, want 405", r.Status)
	}
}

func TestAProxyPassesTheHubsAnswersOnAndItsFailuresAsTheClientReadsThem(t *testing.T) {
	hub := newFakeHub(t)
	env := newProxy(t, hub)
	if r := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/revision/"+hubSHA, nil, nil); !strings.Contains(r.Body, `"pipeline_tag"`) {
		t.Errorf("information on a revision by its hash = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/refs", nil, nil); !strings.Contains(r.Body, `"targetCommit":"`+hubSHA+`"`) {
		t.Errorf("refs through the proxy = %d %s", r.Status, r.Body)
	}
	// A revision whose name holds slashes comes escaped, as the client sends it.
	if r := env.Do(t, http.MethodGet, proxyBase+"/api/models/acme/llm/revision/refs%2Fpr%2F1", nil, nil); !strings.Contains(r.Body, `"sha":"`+hubSHA+`"`) {
		t.Errorf("information on refs/pr/1 = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/refs%2Fpr%2F1/config.json", nil, nil); r.Body != "{}" || r.Header.Get("X-Repo-Commit") != hubSHA {
		t.Errorf("a file at refs/pr/1 = %d %q", r.Status, r.Body)
	}
	paths := env.Do(t, http.MethodPost, proxyBase+"/api/models/acme/llm/paths-info/main", strings.NewReader("paths=model.bin"),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
	if !strings.Contains(paths.Body, `"xetHash":"`+hub.file.String()+`"`) {
		t.Errorf("paths-info through the proxy = %d %s", paths.Status, paths.Body)
	}
	if r := env.Do(t, http.MethodGet, proxyBase+"/acme/none/resolve/main/a", nil, nil); r.Status != http.StatusNotFound || r.Header.Get("X-Error-Code") != "RepoNotFound" {
		t.Errorf("a project the Hub lacks = %d %s", r.Status, r.Header.Get("X-Error-Code"))
	}
	if r := env.Do(t, http.MethodGet, proxyBase+"/acme/llm/resolve/main/broken.txt", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("a file the Hub fails to serve = %d, want 502", r.Status)
	}
	if r := env.Do(t, http.MethodPost, proxyBase+"/api/models/acme/llm/preupload/main", strings.NewReader(`{"files":[]}`), nil); r.Status != http.StatusMethodNotAllowed {
		t.Errorf("a preupload to a proxy = %d, want 405", r.Status)
	}
}
