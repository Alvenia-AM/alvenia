// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
	"github.com/alvenia-am/alvenia/internal/snapshot"
)

// testFormat treats .json files as mutable indexes, everything else as released artifacts.
type testFormat struct{}

func (testFormat) Name() string {
	return "test"
}

func (testFormat) Mutable(
	path string,
) bool {
	return strings.HasSuffix(path, ".json")
}

func (testFormat) Handler(
	repo meta.Repository,
	svc *Service,
) http.Handler {
	return svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, path string) {
		if _, err := svc.Store(r.Context(), repo, Upload{Path: path, ContentType: r.Header.Get("Content-Type")}, r.Body); err != nil {
			svc.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
}

// stubAuthorizer answers every request with err, nil by default.
type stubAuthorizer struct {
	err       error
	lastWrite bool
}

func (a *stubAuthorizer) Authorize(
	_ *http.Request,
	_ meta.Repository,
	write bool,
) error {
	a.lastWrite = write
	return a.err
}

// remote is a fake upstream repository counting the requests it serves.
type remote struct {
	mu        sync.Mutex
	files     map[string]string
	status    int
	delay     time.Duration
	hits      atomic.Int32
	srv       *httptest.Server
	userAgent string
}

func newRemote(
	t *testing.T,
	files map[string]string,
) *remote {
	rm := &remote{files: files}
	rm.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rm.hits.Add(1)
		time.Sleep(rm.delay)
		rm.mu.Lock()
		defer rm.mu.Unlock()
		rm.userAgent = r.UserAgent()
		if rm.status != 0 {
			w.WriteHeader(rm.status)
			return
		}
		body, ok := rm.files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(rm.srv.Close)
	return rm
}

func (rm *remote) set(
	path string,
	body string,
	status int,
) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.files[path] = body
	rm.status = status
}

type fixture struct {
	authz stubAuthorizer
	db    *meta.DB
	// pool reaches the database directly, to set up what no rule would.
	pool  *pgxpool.Pool
	svc   *Service
	store int64
	// org is the default organization, where repo creates the repositories.
	org int64
	now time.Time
}

func newFixture(
	t *testing.T,
) *fixture {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := meta.New(pool, keys)
	org, err := db.OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := db.CreateBlobStore(ctx, meta.BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "` + t.TempDir() + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: db, pool: pool, store: bs.ID, org: org.ID, now: time.Now()}
	f.svc = NewService(db, &f.authz, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), testFormat{})
	f.svc.now = func() time.Time {
		return f.now
	}
	return f
}

func (f *fixture) repo(
	t *testing.T,
	r meta.Repository,
) meta.Repository {
	t.Helper()
	r.Format = "test"
	r.OrganizationID = f.org
	if r.Type != meta.Group {
		r.BlobStoreID = f.store
	}
	if r.MetadataMaxAge == 0 {
		r.MetadataMaxAge = time.Hour
	}
	created, err := f.db.CreateRepository(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func (f *fixture) group(
	t *testing.T,
	name string,
	members ...meta.Repository,
) meta.Repository {
	t.Helper()
	g := f.repo(t, meta.Repository{Name: name, Type: meta.Group})
	ids := make([]int64, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	if err := f.db.SetGroupMembers(context.Background(), g.ID, ids); err != nil {
		t.Fatal(err)
	}
	return g
}

func (f *fixture) put(
	t *testing.T,
	repo meta.Repository,
	path string,
	body string,
) {
	t.Helper()
	if _, err := f.svc.Store(context.Background(), repo, Upload{Path: path, ContentType: "text/plain"}, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) get(
	t *testing.T,
	repo meta.Repository,
	path string,
) (string, error) {
	t.Helper()
	c, err := f.svc.Get(context.Background(), repo, path)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	b, err := io.ReadAll(c.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), nil
}

func expect(
	t *testing.T,
	got string,
	err error,
	want string,
) {
	t.Helper()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != want {
		t.Errorf("Get = %q, want %q", got, want)
	}
}

func TestHostedStoresReplacesAndDeletes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})

	f.put(t, hosted, "a/b.txt", "v1")
	got, err := f.get(t, hosted, "a/b.txt")
	expect(t, got, err, "v1")

	f.put(t, hosted, "a/b.txt", "v2")
	got, err = f.get(t, hosted, "a/b.txt")
	expect(t, got, err, "v2")

	if err := f.svc.Delete(ctx, hosted, "a/b.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.get(t, hosted, "a/b.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := f.svc.Delete(ctx, hosted, "a/b.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Delete = %v, want ErrNotFound", err)
	}
}

func TestContentNotMatchingItsDigestIsNotRecorded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	if _, err := f.svc.Store(ctx, hosted, Upload{Path: "pkg/a.bin", Digest: "00"}, strings.NewReader("hello")); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("a wrong digest = %v, want ErrDigestMismatch", err)
	}
	if _, err := f.get(t, hosted, "pkg/a.bin"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the refused content = %v, want it unrecorded", err)
	}
	// The SHA-256 of "hello".
	right := blob.Digest("2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824")
	rec, err := f.db.BlobStore(ctx, f.store)
	if err != nil {
		t.Fatal(err)
	}
	st, err := blob.Open(rec.Type, rec.Config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Stat(ctx, right); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("the refused content is stored: %v", err)
	}
	if usage, err := f.db.BlobStoreUsage(ctx, []int64{f.store}); err != nil || usage[f.store].Count != 0 {
		t.Errorf("blobs recorded after a refused content = %+v, %v, want none", usage, err)
	}
	if _, err := f.svc.Store(ctx, hosted, Upload{Path: "pkg/a.bin", Digest: right}, strings.NewReader("hello")); err != nil {
		t.Errorf("the right digest = %v", err)
	}
}

func TestOnlyAProxyForwardsARequestToItsRemote(t *testing.T) {
	f := newFixture(t)
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	if _, err := f.svc.Forward(context.Background(), hosted, http.MethodPost, "x", http.Header{}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("Forward from a hosted repository = %v, want ErrNotFound", err)
	}
}

func TestOnlyHostedRepositoriesAcceptUploads(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	group := f.group(t, "group")
	for _, repo := range []meta.Repository{proxy, group} {
		if _, err := f.svc.Store(ctx, repo, Upload{Path: "x"}, strings.NewReader("x")); !errors.Is(err, ErrReadOnly) {
			t.Errorf("Store to %s = %v, want ErrReadOnly", repo.Type, err)
		}
	}
	if err := f.svc.Delete(ctx, group, "x"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("Delete from group = %v, want ErrReadOnly", err)
	}
}

func TestProxyFetchesAReleasedArtifactOnce(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{"lib-1.0.jar": "jar"})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL + "/"})

	for range 2 {
		got, err := f.get(t, proxy, "lib-1.0.jar")
		expect(t, got, err, "jar")
	}
	f.now = f.now.Add(365 * 24 * time.Hour)
	got, err := f.get(t, proxy, "lib-1.0.jar")
	expect(t, got, err, "jar")
	if n := rm.hits.Load(); n != 1 {
		t.Errorf("remote hit %d times, want 1: a released artifact is never refetched", n)
	}
	if !strings.HasPrefix(rm.userAgent, "Alvenia") {
		t.Errorf("the proxy fetched as %q: Maven Central refuses the default Go user agent", rm.userAgent)
	}
}

func TestProxyRevalidatesAMutableIndexAfterItsMaxAge(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{"index.json": "v1"})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL, MetadataMaxAge: time.Hour})

	got, err := f.get(t, proxy, "index.json")
	expect(t, got, err, "v1")
	rm.set("index.json", "v2", 0)

	f.now = f.now.Add(59 * time.Minute)
	got, err = f.get(t, proxy, "index.json")
	expect(t, got, err, "v1")

	f.now = f.now.Add(2 * time.Hour)
	got, err = f.get(t, proxy, "index.json")
	expect(t, got, err, "v2")
	if n := rm.hits.Load(); n != 2 {
		t.Errorf("remote hit %d times, want 2", n)
	}
}

func TestProxyServesItsStaleCopyWhenTheRemoteFails(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{"index.json": "cached"})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL})

	got, err := f.get(t, proxy, "index.json")
	expect(t, got, err, "cached")
	rm.set("index.json", "unreachable", http.StatusBadGateway)
	f.now = f.now.Add(48 * time.Hour)

	got, err = f.get(t, proxy, "index.json")
	expect(t, got, err, "cached")

	_, err = f.get(t, proxy, "never-cached.json")
	if !errors.Is(err, ErrRemote) {
		t.Errorf("uncached asset on a failing remote = %v, want ErrRemote", err)
	}
}

func TestProxyPassesOnARemoteNotFoundWithoutCaching(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL})
	if _, err := f.get(t, proxy, "missing.jar"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v, want ErrNotFound", err)
	}
	if _, err := f.db.Asset(context.Background(), proxy.ID, "missing.jar"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("a remote 404 left an asset: %v", err)
	}
}

func TestRouterAnswersARemoteFailureWithBadGateway(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{})
	rm.set("x", "", http.StatusTooManyRequests)
	f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL})
	srv := httptest.NewServer(f.svc.Router())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/repository/default/proxy/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("remote 429 answered %d, want 502", resp.StatusCode)
	}
}

func TestConcurrentRequestsShareOneRemoteFetch(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{"big.bin": "content"})
	rm.delay = 300 * time.Millisecond
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := f.get(t, proxy, "big.bin")
			expect(t, got, err, "content")
		})
	}
	wg.Wait()
	if n := rm.hits.Load(); n != 1 {
		t.Errorf("8 concurrent requests hit the remote %d times, want 1", n)
	}
}

func TestGroupServesTheFirstMemberHoldingThePath(t *testing.T) {
	f := newFixture(t)
	first := f.repo(t, meta.Repository{Name: "first", Type: meta.Hosted})
	second := f.repo(t, meta.Repository{Name: "second", Type: meta.Hosted})
	group := f.group(t, "group", first, second)
	f.put(t, first, "both", "from first")
	f.put(t, second, "both", "from second")
	f.put(t, second, "only-second", "second")

	got, err := f.get(t, group, "both")
	expect(t, got, err, "from first")
	got, err = f.get(t, group, "only-second")
	expect(t, got, err, "second")
	if _, err := f.get(t, group, "nowhere"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v, want ErrNotFound", err)
	}
}

func TestGroupReportsAFailingMemberOnlyWhenNoneMatched(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{})
	rm.set("x", "", http.StatusInternalServerError)
	failing := f.repo(t, meta.Repository{Name: "failing", Type: meta.Proxy, RemoteURL: rm.srv.URL})
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	f.put(t, hosted, "present", "ok")
	group := f.group(t, "group", failing, hosted)

	got, err := f.get(t, group, "present")
	expect(t, got, err, "ok")
	if _, err := f.get(t, group, "absent"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v, want the member failure, not a 404 hiding an outage", err)
	}
}

func TestNestedGroupsResolveAndACycleEnds(t *testing.T) {
	f := newFixture(t)
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	f.put(t, hosted, "file", "nested")
	inner := f.group(t, "inner", hosted)
	outer := f.group(t, "outer", inner)
	got, err := f.get(t, outer, "file")
	expect(t, got, err, "nested")

	if err := f.db.SetGroupMembers(context.Background(), inner.ID, []int64{outer.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.get(t, outer, "file"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get through a cycle = %v, want ErrNotFound", err)
	}
}

func TestAnIndexedAssetKeepsItsAttributesUntilReplaced(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	if _, err := f.svc.Store(ctx, proxy, Upload{Path: "a", Attributes: []byte(`{}`)}, strings.NewReader("a")); !errors.Is(err, ErrReadOnly) {
		t.Errorf("Store to a proxy = %v, want ErrReadOnly", err)
	}
	if _, err := f.svc.Store(ctx, hosted, Upload{Path: "a", Attributes: []byte(`{"name": "a"}`)}, strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
	f.put(t, hosted, "b", "b")
	assets, err := f.svc.AssetsUnder(ctx, hosted, "")
	if err != nil || len(assets) != 2 {
		t.Fatalf("AssetsUnder = %v, %v; want a and b", assets, err)
	}
	if string(assets[0].Attributes) != `{"name": "a"}` || assets[1].Attributes != nil {
		t.Errorf("attributes = %s, %s; want a's JSON and none for b", assets[0].Attributes, assets[1].Attributes)
	}
	// Replaced by a plain Put, the asset no longer says what its former content said.
	f.put(t, hosted, "a", "a2")
	if a, err := f.db.Asset(ctx, hosted.ID, "a"); err != nil || a.Attributes != nil {
		t.Errorf("attributes after a plain Put = %s, %v; want none", a.Attributes, err)
	}
}

func TestANewUploadNeverReplacesAnAssetEvenRacing(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	var wg sync.WaitGroup
	var stored, refused atomic.Int32
	for i := range 8 {
		wg.Go(func() {
			_, err := f.svc.Store(ctx, hosted, Upload{Path: "v1", New: true}, strings.NewReader(strconv.Itoa(i)))
			switch {
			case err == nil:
				stored.Add(1)
			case errors.Is(err, ErrExists):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if stored.Load() != 1 || refused.Load() != 7 {
		t.Errorf("8 racing new uploads: %d stored, %d refused; want 1 and 7", stored.Load(), refused.Load())
	}
	// A format passing ErrExists to WriteError answers 409.
	w := httptest.NewRecorder()
	f.svc.WriteError(w, httptest.NewRequest(http.MethodPut, "/", nil), fmt.Errorf("v1: %w", ErrExists))
	if w.Code != http.StatusConflict {
		t.Errorf("WriteError(ErrExists) = %d, want 409", w.Code)
	}
}

func TestLeavesFlattenNestedGroupsInOrderEachOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	a := f.repo(t, meta.Repository{Name: "a", Type: meta.Hosted})
	b := f.repo(t, meta.Repository{Name: "b", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	c := f.repo(t, meta.Repository{Name: "c", Type: meta.Hosted})
	inner := f.group(t, "inner", b, a)
	outer := f.group(t, "outer", a, inner, c)
	names := func(repo meta.Repository) []string {
		t.Helper()
		leaves, err := f.svc.Leaves(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range leaves {
			out = append(out, l.Name)
		}
		return out
	}
	if got := names(outer); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("leaves of outer = %v, want [a b c]", got)
	}
	if got := names(a); !slices.Equal(got, []string{"a"}) {
		t.Errorf("leaves of a hosted repository = %v, want itself", got)
	}
	if err := f.db.SetGroupMembers(ctx, inner.ID, []int64{outer.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	if got := names(outer); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("leaves through a cycle = %v, want [a b c]", got)
	}
}

func TestBaseURLFollowsTheProxyScheme(t *testing.T) {
	r := httptest.NewRequest("GET", "http://repo.example.org:8081/", nil)
	if got := BaseURL(r); got != "http://repo.example.org:8081" {
		t.Errorf("plain = %q", got)
	}
	r.Header.Set("X-Forwarded-Proto", "https")
	if got := BaseURL(r); got != "https://repo.example.org:8081" {
		t.Errorf("behind TLS proxy = %q", got)
	}
}

func TestCleanPath(t *testing.T) {
	for _, ok := range []string{"a", "a/b.jar", "org/x/1.0/x-1.0.pom", ".npmrc"} {
		if _, err := CleanPath(ok); err != nil {
			t.Errorf("CleanPath(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/a", "a/", "a//b", "../a", "a/../b", "a/./b", "."} {
		if _, err := CleanPath(bad); !errors.Is(err, ErrBadPath) {
			t.Errorf("CleanPath(%q) accepted", bad)
		}
	}
}

func TestRouterDispatchesToTheRepositoryFormat(t *testing.T) {
	f := newFixture(t)
	f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	srv := httptest.NewServer(f.svc.Router())
	t.Cleanup(srv.Close)

	do := func(method string, path string, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = resp.Body.Close()
		})
		return resp
	}

	if resp := do(http.MethodPut, "/repository/default/hosted/dir/file.txt", "hello"); resp.StatusCode != http.StatusCreated || !f.authz.lastWrite {
		t.Fatalf("PUT = %d, authorized as a write: %v", resp.StatusCode, f.authz.lastWrite)
	}
	resp := do(http.MethodGet, "/repository/default/hosted/dir/file.txt", "")
	if f.authz.lastWrite {
		t.Error("GET authorized as a write")
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(b) != "hello" {
		t.Errorf("GET = %d %q", resp.StatusCode, b)
	}
	if etag := resp.Header.Get("ETag"); !strings.HasPrefix(etag, `"2cf24dba`) {
		t.Errorf("ETag = %q, want the sha256 of the content", etag)
	}
	if resp := do(http.MethodHead, "/repository/default/hosted/dir/file.txt", ""); resp.StatusCode != http.StatusOK || resp.ContentLength != 5 {
		t.Errorf("HEAD = %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if resp := do(http.MethodPost, "/repository/default/hosted/dir/file.txt", ""); resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") == "" {
		t.Errorf("POST = %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	if resp := do(http.MethodDelete, "/repository/default/hosted/dir/file.txt", ""); resp.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE = %d", resp.StatusCode)
	}
	for path, want := range map[string]int{
		"/repository/default/unknown/file.txt": http.StatusNotFound,
		"/repository/default/hosted/missing":   http.StatusNotFound,
		"/repository/default/hosted/a//b":      http.StatusBadRequest,
		// The repository is reached through its organization only.
		"/repository/hosted/dir/file.txt": http.StatusNotFound,
		"/repository/nope/hosted/dir/x":   http.StatusNotFound,
		"/repository/default/":            http.StatusNotFound,
	} {
		if resp := do(http.MethodGet, path, ""); resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestRouterAnswersADenialWithItsStatus(t *testing.T) {
	f := newFixture(t)
	f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	srv := httptest.NewServer(f.svc.Router())
	t.Cleanup(srv.Close)
	for err, want := range map[error]int{ErrUnauthenticated: http.StatusUnauthorized, ErrForbidden: http.StatusForbidden} {
		f.authz.err = err
		resp, getErr := http.Get(srv.URL + "/repository/default/hosted/file")
		if getErr != nil {
			t.Fatal(getErr)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%v answered %d, want %d", err, resp.StatusCode, want)
		}
		if want == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") == "" {
			t.Error("401 without WWW-Authenticate: clients would not send their credentials")
		}
	}
}

func TestExistsLooksOnlyAtTheRepositoryItself(t *testing.T) {
	f := newFixture(t)
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	group := f.group(t, "group", hosted)
	f.put(t, hosted, "file", "x")
	for repo, want := range map[*meta.Repository]bool{&hosted: true, &group: false} {
		got, err := f.svc.Exists(context.Background(), *repo, "file")
		if err != nil || got != want {
			t.Errorf("Exists in %s = %v, %v, want %v", repo.Name, got, err, want)
		}
	}
}

// fetchingFormat answers every fetch itself, as a format whose remotes need a protocol of their own.
type fetchingFormat struct {
	testFormat
	err error
}

func (f fetchingFormat) Name() string {
	return "fetching"
}

func (f fetchingFormat) Fetch(
	_ context.Context,
	_ *http.Client,
	_ meta.Repository,
	path string,
) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"x/fetched"}}, Body: io.NopCloser(strings.NewReader("fetched " + path))}, nil
}

func TestAFetcherFormatFetchesForItsProxies(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for i, c := range []struct {
		err  error
		want error
	}{{nil, nil}, {ErrNotFound, ErrNotFound}, {errors.New("boom"), ErrRemote}} {
		f.svc = NewService(f.db, &f.authz, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), fetchingFormat{err: c.err})
		repo, err := f.db.CreateRepository(ctx, meta.Repository{OrganizationID: f.org, Name: "proxy" + strconv.Itoa(i), Format: "fetching", Type: meta.Proxy, BlobStoreID: f.store, RemoteURL: "http://unused", MetadataMaxAge: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.get(t, repo, "a/b")
		if c.want == nil && (err != nil || got != "fetched a/b") {
			t.Errorf("Get = %q, %v, want the fetcher's answer", got, err)
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("fetcher error %v surfaced as %v, want %v", c.err, err, c.want)
		}
	}
	if names := f.svc.Formats(); len(names) != 1 || names[0].Name() != "fetching" {
		t.Errorf("Formats = %v", names)
	}
}

func TestListShowsWhatTheRepositoryHolds(t *testing.T) {
	f := newFixture(t)
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	f.put(t, hosted, "dir/a", "1")
	f.put(t, hosted, "dir/sub/b", "2")
	f.put(t, hosted, "dir/sub/c", "3")
	entries, err := f.svc.List(context.Background(), hosted, "dir/")
	if err != nil || len(entries) != 2 || entries[0].Name != "sub" || !entries[0].Dir || entries[0].Size != 0 || entries[1].Name != "a" {
		t.Fatalf("List = %+v, %v", entries, err)
	}
	b, err := f.db.Asset(context.Background(), hosted.ID, "dir/sub/b")
	if err != nil {
		t.Fatal(err)
	}
	if !entries[0].First.Equal(b.CreatedAt) {
		t.Errorf("sub first stored at %v, want %v, when its first file was", entries[0].First, b.CreatedAt)
	}
}

// ungroupedFormat stands for APT or Yum, which offer no group.
type ungroupedFormat struct {
	testFormat
}

func (ungroupedFormat) Name() string {
	return "ungrouped"
}

func (ungroupedFormat) Ungrouped() {}

func TestOnlyAnUngroupedFormatServedOffersNoGroup(t *testing.T) {
	svc := NewService(nil, nil, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), testFormat{}, ungroupedFormat{})
	for format, want := range map[string]bool{"test": true, "ungrouped": false, "unknown": true} {
		if got := svc.Groups(format); got != want {
			t.Errorf("Groups(%q) = %t, want %t", format, got, want)
		}
	}
}

func TestAnAnswerThatCannotBeEncodedIsA500NotACutBody(t *testing.T) {
	w := httptest.NewRecorder()
	WriteJSON(w, httptest.NewRequest(http.MethodGet, "/", nil), map[string]any{"c": make(chan int)})
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "{") {
		t.Errorf("an answer that cannot be encoded = %d %q, want 500", w.Code, w.Body.String())
	}
}

func TestAnIndexWhoseEntriesChangeWhileComputedIsNotKeptForTheFormerState(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	computed := 0
	// The first computation sees an entry arrive under its prefix, as a concurrent upload would.
	compute := func(ctx context.Context) (snapshot.Set, error) {
		computed++
		if computed == 1 {
			if _, err := f.svc.Store(ctx, hosted, Upload{Path: "pool/late", ContentType: "text/plain", Attributes: []byte(`{}`)}, strings.NewReader("late")); err != nil {
				return nil, err
			}
		}
		return snapshot.Set{"list": []byte(fmt.Sprint(computed))}, nil
	}
	if _, err := f.svc.Snapshot(ctx, hosted, "index", "pool/", compute); err != nil {
		t.Fatal(err)
	}
	// The entry goes: the state is the first one again, whose set must not be the one computed with the entry.
	if err := f.svc.Delete(ctx, hosted, "pool/late"); err != nil {
		t.Fatal(err)
	}
	if set, err := f.svc.Snapshot(ctx, hosted, "index", "pool/", compute); err != nil || string(set["list"]) != "2" {
		t.Errorf("the set of the first state = %q, %v; want one computed again", set["list"], err)
	}
}

func TestOnlyAHostedRepositoryHasItsIndexComputedFromItsEntries(t *testing.T) {
	f := newFixture(t)
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	group := f.group(t, "all", hosted)
	_, err := f.svc.Snapshot(context.Background(), group, "index", "pool/", func(context.Context) (snapshot.Set, error) {
		return snapshot.Set{}, nil
	})
	if !errors.Is(err, ErrReadOnly) {
		t.Errorf("the index of a group = %v, want ErrReadOnly", err)
	}
}
