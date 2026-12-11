// SPDX-License-Identifier: EUPL-1.2

// Package oci serves the OCI Distribution API that docker, podman and containerd push to and pull from.
//
// Clients only address a registry at its root, so the API is served under /v2/,
// the first path segment naming the repository: host/<repository>/<image>:<tag>.
// Inside a repository an image keeps its blobs at <image>/blobs/sha256:<hex> and
// its manifests at <image>/manifests/sha256:<hex>, a tag being a second asset at
// <image>/manifests/<tag> holding the same bytes. The digest of a blob or a
// manifest is the SHA-256 of its bytes, exactly the address the blob store already
// uses, so a manifest's digest is read from its asset without parsing it.
//
// Blobs and manifests addressed by digest never change; a tag moves, so a proxy
// revalidates it after the repository's metadata max age. A proxy authenticates
// to its remote with the anonymous Bearer token flow Docker Hub requires.
//
// A manifest naming a subject, such as a cosign signature, keeps it as its asset's
// attributes, which the referrers API lists; deleting a manifest by digest takes
// the tags naming it too. An upload may mount a blob another repository holds.
//
// Uploads arrive in chunks across several requests and are spooled on the
// instance that started them: a deployment of several instances needs sticky
// sessions on /v2/ until uploads move to shared storage.
package oci

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Name is the format name repositories use.
const Name = "docker"

const (
	// digestHeader carries the digest of a blob or manifest in responses.
	digestHeader = "Docker-Content-Digest"
	// digestPrefix starts every digest: sha256 is the only algorithm stored.
	digestPrefix = "sha256:"
)

// Format is the OCI format; it holds the uploads in progress, spooled in a directory that no file name
// can leave.
type Format struct {
	spool *os.Root

	mu      sync.Mutex
	uploads map[string]upload
}

var (
	_ core.Format  = (*Format)(nil)
	_ core.Fetcher = (*Format)(nil)
	_ core.Fronted = (*Format)(nil)
)

// New spools uploads in dir, created if needed.
func New(
	dir string,
) (*Format, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	spool, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Format{spool: spool, uploads: map[string]upload{}}, nil
}

func (*Format) Name() string {
	return Name
}

// MaxUpload bounds a layer, counted over every chunk of its upload.
func (*Format) MaxUpload() int64 {
	return 10 << 30
}

// Mutable is true for a manifest addressed by tag only.
func (*Format) Mutable(
	p string,
) bool {
	// The referrers of a manifest change as signatures and attestations arrive.
	if strings.Contains(p, "/referrers/") {
		return true
	}
	_, ref, ok := strings.Cut(p, "/manifests/")
	return ok && !strings.HasPrefix(ref, digestPrefix)
}

// registryPath returns the absolute registry API path of rest inside repo, for Location headers; built from the
// constant /v2/ root, it never leads off this host.
func registryPath(
	repo meta.Repository,
	rest string,
) string {
	return "/v2/" + repo.QualifiedName() + "/" + rest
}

// Front serves the API root: /v2/ answers the version check, /v2/<organization>/<repository>/... goes to the
// repository, so an image is named <host>/<organization>/<repository>/<image>.
func (*Format) Front(
	svc *core.Service,
) map[string]http.Handler {
	return map[string]http.Handler{"/v2/": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		rest := strings.TrimPrefix(r.URL.Path, "/v2/")
		if rest == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{}"))
			return
		}
		org, rest, _ := strings.Cut(rest, "/")
		name, rest, _ := strings.Cut(rest, "/")
		svc.Dispatch(w, r, org, name, rest, Name)
	})}
}

// route is a parsed request path: the image and what is asked of it.
type route struct {
	Image string
	Kind  string
	// Ref is the tag or digest of a manifest, the digest of a blob, the id of an upload.
	Ref string
}

// parseRoute splits <image>/manifests/<ref>, <image>/blobs/<digest>, <image>/blobs/uploads/[<id>],
// <image>/tags/list and <image>/referrers/<digest>, the image name possibly holding slashes.
func parseRoute(
	p string,
) (route, bool) {
	for _, kind := range []string{"/blobs/uploads/", "/manifests/", "/blobs/", "/tags/list", "/referrers/"} {
		i := strings.LastIndex(p, kind)
		if i <= 0 {
			continue
		}
		rt := route{Image: p[:i], Kind: strings.Trim(kind, "/"), Ref: p[i+len(kind):]}
		if !validImage(rt.Image) || strings.Contains(rt.Ref, "/") || (kind == "/tags/list" && rt.Ref != "") {
			return route{}, false
		}
		return rt, true
	}
	return route{}, false
}

// validImage accepts the repository names of the distribution spec: lowercase path components.
func validImage(
	image string,
) bool {
	for seg := range strings.SplitSeq(image, "/") {
		if seg == "" || seg[0] == '.' || seg[0] == '-' || seg[0] == '_' {
			return false
		}
		for _, c := range seg {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && !strings.ContainsRune("._-", c) {
				return false
			}
		}
	}
	return true
}

// validDigest accepts the only digest algorithm stored: sha256:<64 lowercase hex>.
func validDigest(
	d string,
) bool {
	h, ok := strings.CutPrefix(d, digestPrefix)
	if !ok || len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil && strings.ToLower(h) == h
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// fail answers with the error body of the distribution spec.
func fail(
	w http.ResponseWriter,
	status int,
	code string,
	message string,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string][]apiError{"errors": {{Code: code, Message: message}}})
}

// writeErr answers a core error, with the spec's codes for what a client looks up.
func writeErr(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	err error,
	unknown string,
) {
	if errorsIsNotFound(err) {
		fail(w, http.StatusNotFound, unknown, "not found")
		return
	}
	svc.WriteError(w, r, err)
}

func (f *Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		rt, ok := parseRoute(strings.TrimPrefix(r.URL.Path, "/"))
		if !ok {
			fail(w, http.StatusNotFound, "NAME_INVALID", "invalid repository path")
			return
		}
		switch {
		case rt.Kind == "manifests" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			getManifest(w, r, repo, svc, rt)
		case rt.Kind == "manifests" && r.Method == http.MethodPut:
			putManifest(w, r, repo, svc, rt)
		case rt.Kind == "manifests" && r.Method == http.MethodDelete && repo.Type == meta.Hosted:
			deleteManifest(w, r, repo, svc, rt)
		case rt.Kind == "referrers" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			listReferrers(w, r, repo, svc, rt)
		case rt.Kind == "blobs" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			getBlob(w, r, repo, svc, rt)
		case rt.Kind == "blobs/uploads":
			f.upload(w, r, repo, svc, rt)
		case rt.Kind == "tags/list" && r.Method == http.MethodGet:
			listTags(w, r, repo, svc, rt)
		default:
			fail(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "unsupported operation")
		}
	})
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
