// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func digestOf(
	s string,
) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestParseRoute(t *testing.T) {
	d := digestOf("x")
	for p, want := range map[string]route{
		"alpine/manifests/3.20":          {Image: "alpine", Kind: "manifests", Ref: "3.20"},
		"acme/tools/base/manifests/" + d: {Image: "acme/tools/base", Kind: "manifests", Ref: d},
		"acme/base/blobs/" + d:           {Image: "acme/base", Kind: "blobs", Ref: d},
		"acme/base/blobs/uploads/":       {Image: "acme/base", Kind: "blobs/uploads"},
		"acme/base/blobs/uploads/abc":    {Image: "acme/base", Kind: "blobs/uploads", Ref: "abc"},
		"acme/base/tags/list":            {Image: "acme/base", Kind: "tags/list"},
		"blobs/manifests/1.0":            {Image: "blobs", Kind: "manifests", Ref: "1.0"},
	} {
		if got, ok := parseRoute(p); !ok || got != want {
			t.Errorf("parseRoute(%s) = %+v, %v, want %+v", p, got, ok, want)
		}
	}
	for _, bad := range []string{"alpine", "manifests/1.0", "Upper/manifests/1", "a//b/manifests/1", "a/manifests/x/y", "a/tags/list/x", "-a/manifests/1"} {
		if _, ok := parseRoute(bad); ok {
			t.Errorf("parseRoute(%s) accepted", bad)
		}
	}
}

func TestOnlyTagsAreMutable(t *testing.T) {
	f := &Format{}
	for p, want := range map[string]bool{
		"alpine/manifests/3.20":             true,
		"alpine/manifests/" + digestOf("x"): false,
		"alpine/blobs/" + digestOf("x"):     false,
		"alpine/referrers/" + digestOf("x"): true,
	} {
		if got := f.Mutable(p); got != want {
			t.Errorf("Mutable(%s) = %v, want %v", p, got, want)
		}
	}
}

func newEnv(
	t *testing.T,
) *coretest.Env {
	env := coretest.New(t, &Format{}, raw.Format{})
	env.Repository(t, meta.Repository{Name: "images", Format: Name, Type: meta.Hosted})
	return env
}

func TestAChunkedUploadIsCheckedThenStored(t *testing.T) {
	env := newEnv(t)
	start := env.Do(t, http.MethodPost, "/v2/default/images/acme/base/blobs/uploads/", nil, nil)
	location := start.Header.Get("Location")
	if start.Status != http.StatusAccepted || !strings.HasPrefix(location, "/v2/default/images/acme/base/blobs/uploads/") {
		t.Fatalf("POST = %d, Location %q", start.Status, location)
	}
	patch := env.Do(t, http.MethodPatch, location, strings.NewReader("hello "), nil)
	if patch.Status != http.StatusAccepted || patch.Header.Get("Range") != "0-5" {
		t.Errorf("PATCH = %d, Range %q", patch.Status, patch.Header.Get("Range"))
	}
	if r := env.Do(t, http.MethodPut, location+"?digest="+digestOf("wrong"), strings.NewReader("world"), nil); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "DIGEST_INVALID") {
		t.Errorf("PUT with a wrong digest = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodHead, "/v2/default/images/acme/base/blobs/"+digestOf("hello world"), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a rejected upload was stored: HEAD = %d", r.Status)
	}

	location = env.Do(t, http.MethodPost, "/v2/default/images/acme/base/blobs/uploads/", nil, nil).Header.Get("Location")
	env.Do(t, http.MethodPatch, location, strings.NewReader("hello "), nil)
	if r := env.Do(t, http.MethodPut, "/v2/default/images/acme/other/blobs/uploads/"+location[strings.LastIndex(location, "/")+1:]+"?digest="+digestOf("hello world"), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("finishing another image's upload = %d, want 404", r.Status)
	}
	done := env.Do(t, http.MethodPut, location+"?digest="+digestOf("hello world"), strings.NewReader("world"), nil)
	if done.Status != http.StatusCreated || done.Header.Get("Docker-Content-Digest") != digestOf("hello world") {
		t.Fatalf("PUT = %d %s", done.Status, done.Body)
	}
	blob := env.Do(t, http.MethodGet, done.Header.Get("Location"), nil, nil)
	if blob.Body != "hello world" || blob.Header.Get("Docker-Content-Digest") != digestOf("hello world") {
		t.Errorf("GET blob = %q, digest %q", blob.Body, blob.Header.Get("Docker-Content-Digest"))
	}
	if r := env.Do(t, http.MethodPatch, location, strings.NewReader("more"), nil); r.Status != http.StatusNotFound {
		t.Errorf("a finished upload still accepts chunks: %d", r.Status)
	}
}

func TestALayerPastTheLimitIsGivenUpWhicheverChunkCrossesIt(t *testing.T) {
	env := coretest.New(t, &Format{})
	env.Repository(t, meta.Repository{Name: "small", Format: Name, Type: meta.Hosted, MaxUploadBytes: 10})
	start := env.Do(t, http.MethodPost, "/v2/default/small/acme/base/blobs/uploads/", nil, nil)
	location := start.Header.Get("Location")
	if start.Status != http.StatusAccepted {
		t.Fatalf("POST = %d", start.Status)
	}
	// Each chunk fits; the second makes the layer 12 bytes, past the 10 allowed.
	if r := env.Do(t, http.MethodPatch, location, strings.NewReader("123456"), nil); r.Status != http.StatusAccepted {
		t.Fatalf("first PATCH = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPatch, location, strings.NewReader("789012"), nil); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("second PATCH = %d %s, want 413", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, location, nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the upload after its refusal = %d, want it given up (404)", r.Status)
	}
	// A layer sent in one request past the limit is refused as well.
	if r := env.Do(t, http.MethodPost, "/v2/default/small/acme/base/blobs/uploads/?digest="+digestOf("eleven byte"), strings.NewReader("eleven byte"), nil); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("a monolithic upload of 11 bytes = %d, want 413", r.Status)
	}
}

func TestAMonolithicUpload(t *testing.T) {
	env := newEnv(t)
	r := env.Do(t, http.MethodPost, "/v2/default/images/acme/base/blobs/uploads/?digest="+digestOf("layer"), strings.NewReader("layer"), nil)
	if r.Status != http.StatusCreated {
		t.Fatalf("POST with digest = %d %s", r.Status, r.Body)
	}
	if got := r.Header.Get("Location"); got != "/v2/default/images/acme/base/blobs/"+digestOf("layer") {
		t.Errorf("Location = %q, want the blob under its organization and repository", got)
	}
	if got := env.Do(t, http.MethodGet, "/v2/default/images/acme/base/blobs/"+digestOf("layer"), nil, nil).Body; got != "layer" {
		t.Errorf("blob = %q", got)
	}
}

func TestManifestsByTagAndDigest(t *testing.T) {
	env := newEnv(t)
	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`
	ct := http.Header{"Content-Type": {"application/vnd.oci.image.manifest.v1+json"}}
	put := env.Do(t, http.MethodPut, "/v2/default/images/acme/base/manifests/1.0", strings.NewReader(manifest), ct)
	if put.Status != http.StatusCreated || put.Header.Get("Docker-Content-Digest") != digestOf(manifest) {
		t.Fatalf("PUT manifest = %d %s", put.Status, put.Body)
	}
	if got := put.Header.Get("Location"); got != "/v2/default/images/acme/base/manifests/"+digestOf(manifest) {
		t.Errorf("Location = %q, want the manifest under its organization and repository", got)
	}
	for _, ref := range []string{"1.0", digestOf(manifest)} {
		r := env.Do(t, http.MethodGet, "/v2/default/images/acme/base/manifests/"+ref, nil, nil)
		if r.Body != manifest || r.Header.Get("Content-Type") != ct.Get("Content-Type") || r.Header.Get("Docker-Content-Digest") != digestOf(manifest) {
			t.Errorf("GET manifest %s = %q, %q, %q", ref, r.Body, r.Header.Get("Content-Type"), r.Header.Get("Docker-Content-Digest"))
		}
	}
	if r := env.Do(t, http.MethodPut, "/v2/default/images/acme/base/manifests/"+digestOf("other"), strings.NewReader(manifest), ct); r.Status != http.StatusBadRequest {
		t.Errorf("manifest under a digest it does not have = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodPut, "/v2/default/images/acme/base/manifests/.bad", strings.NewReader(manifest), ct); r.Status != http.StatusBadRequest {
		t.Errorf("invalid tag = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodPut, "/v2/default/images/acme/base/manifests/2.0", strings.NewReader("not json"), ct); r.Status != http.StatusBadRequest {
		t.Errorf("non-JSON manifest = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/v2/default/images/acme/base/manifests/9.9", nil, nil); r.Status != http.StatusNotFound || !strings.Contains(r.Body, "MANIFEST_UNKNOWN") {
		t.Errorf("unknown tag = %d %s", r.Status, r.Body)
	}
	tags := env.Do(t, http.MethodGet, "/v2/default/images/acme/base/tags/list", nil, nil)
	if tags.Body != `{"name":"acme/base","tags":["1.0"]}`+"\n" {
		t.Errorf("tags/list = %s", tags.Body)
	}
}

func TestTheAPIRootServesOnlyDockerRepositories(t *testing.T) {
	env := newEnv(t)
	env.Repository(t, meta.Repository{Name: "files", Format: "raw", Type: meta.Hosted})
	root := env.Do(t, http.MethodGet, "/v2/", nil, nil)
	if root.Status != http.StatusOK || root.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Errorf("GET /v2/ = %d, version %q", root.Status, root.Header.Get("Docker-Distribution-API-Version"))
	}
	if r := env.Do(t, http.MethodGet, "/v2/default/files/x/manifests/1", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a raw repository under /v2/ = %d, want 404", r.Status)
	}
	env.User = ""
	if r := env.Do(t, http.MethodGet, "/v2/default/images/acme/base/tags/list", nil, nil); r.Status != http.StatusUnauthorized || r.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("anonymous read of a private repository = %d, challenge %q", r.Status, r.Header.Get("WWW-Authenticate"))
	}
}

// registry is a fake remote that demands a Bearer token from its own token service, as Docker Hub does.
func registry(
	t *testing.T,
	tokens *atomic.Int32,
) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			tokens.Add(1)
			if r.URL.Query().Get("scope") != "repository:tools/base:pull" {
				http.Error(w, "bad scope", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"t0k3n"}`))
		case r.Header.Get("Authorization") != "Bearer t0k3n":
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="fake",scope="repository:tools/base:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v2/tools/base/manifests/1.0" && strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json"):
			w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
			_, _ = w.Write([]byte(`{"schemaVersion":2}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyAuthenticatesToItsRemote(t *testing.T) {
	var tokens atomic.Int32
	remote := registry(t, &tokens)
	env := newEnv(t)
	env.Repository(t, meta.Repository{Name: "upstream", Format: Name, Type: meta.Proxy, RemoteURL: remote.URL})
	r := env.Do(t, http.MethodGet, "/v2/default/upstream/tools/base/manifests/1.0", nil, nil)
	if r.Status != http.StatusOK || r.Body != `{"schemaVersion":2}` || r.Header.Get("Content-Type") != "application/vnd.oci.image.index.v1+json" {
		t.Errorf("proxied manifest = %d %q %q", r.Status, r.Body, r.Header.Get("Content-Type"))
	}
	if tokens.Load() != 1 {
		t.Errorf("token service asked %d times, want 1", tokens.Load())
	}
	if r := env.Do(t, http.MethodGet, "/v2/default/upstream/tools/base/manifests/2.0", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a tag the remote lacks = %d, want 404", r.Status)
	}
}

func TestAProxyGetsItsTokenForItsAccountFromTheServiceItsRemoteNames(t *testing.T) {
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "ci" || password != "s3cret" {
			http.Error(w, "anonymous pulls are limited", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"account-token"}`))
	}))
	t.Cleanup(tokens.Close)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer account-token" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+tokens.URL+`/token",service="hub"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
		_, _ = w.Write([]byte(`{"schemaVersion":2}`))
	}))
	t.Cleanup(remote.Close)
	env := newEnv(t)
	proxy := env.Repository(t, meta.Repository{Name: "hub", Format: Name, Type: meta.Proxy, RemoteURL: remote.URL})
	path := "/v2/default/hub/library/alpine/manifests/3.20"
	if r := env.Do(t, http.MethodGet, path, nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("manifest without the proxy's account = %d, want 502", r.Status)
	}
	if err := env.DB.SetRemoteCredentials(t.Context(), proxy, &meta.RemoteCredentials{Type: meta.RemoteBasic, Username: "ci", Password: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if r := env.Do(t, http.MethodGet, path, nil, nil); r.Status != http.StatusOK || r.Body != `{"schemaVersion":2}` {
		t.Errorf("manifest with the proxy's account = %d %q", r.Status, r.Body)
	}
}
