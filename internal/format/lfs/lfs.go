// SPDX-License-Identifier: EUPL-1.2

// Package lfs serves the Git LFS API that git-lfs uploads large files to and downloads them from, its
// endpoint being <repository>/info/lfs, as lfs.url names it in a project's .lfsconfig.
//
// git-lfs first POSTs a batch of objects, by SHA-256 and size, to info/lfs/objects/batch, then moves each with
// the basic transfer: PUT or GET of info/lfs/objects/<oid>. An object is stored at objects/<oid>, recorded only
// once its content hashes to its oid, so a hosted repository never holds a wrong object, and an object stored
// once is never replaced. A batch asking to download is a read, and answered with every repository a group
// stands for; a batch asking to upload needs write permission and goes to a hosted repository only. A proxy
// has nothing to proxy, an LFS server serving no plain path, and the locking API is not served: git-lfs then
// says so and carries on.
package lfs

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	batchPath = "info/lfs/objects/batch"
	// objectsURL starts the address of an object, as the batch answer links it.
	objectsURL = "info/lfs/objects/"
	// mediaType is the type of every batch request and answer.
	mediaType = "application/vnd.git-lfs+json"
	// maxBatch bounds a batch request: a few hundred bytes per object.
	maxBatch = 10 << 20
)

var validOID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Format is the Git LFS format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
	_ core.Reader      = Format{}
)

func (Format) Name() string {
	return "gitlfs"
}

// MaxUpload is 5 GiB: large files are what Git LFS is for.
func (Format) MaxUpload() int64 {
	return 5 << 30
}

// Mutable is always false: an object is named by its content.
func (Format) Mutable(
	_ string,
) bool {
	return false
}

// Reads is true for a batch, a POST that only asks where objects are; an upload batch then asks for write.
func (Format) Reads(
	r *http.Request,
) bool {
	return isBatch(r)
}

// isBatch reports whether r is a batch, a POST to info/lfs/objects/batch.
func isBatch(
	r *http.Request,
) bool {
	return r.Method == http.MethodPost && strings.TrimPrefix(r.URL.Path, "/") == batchPath
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if isBatch(r) {
			batch(w, r, repo, svc)
			return
		}
		oid, ok := strings.CutPrefix(p, objectsURL)
		if !ok || !validOID.MatchString(oid) {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			c, err := svc.Stream(r.Context(), repo, objectPath(oid))
			if err != nil {
				svc.WriteError(w, r, err)
				return
			}
			svc.ServeContent(w, r, c)
		case http.MethodPut:
			upload(w, r, repo, svc, oid)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

// objectPath is where a repository keeps the object oid.
func objectPath(
	oid string,
) string {
	return "objects/" + oid
}

// upload stores an object, recorded only if its content hashes to oid. Sending an object already held is no
// error: its content is the same, by its name.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	oid string,
) {
	_, err := svc.Store(r.Context(), repo, core.Upload{
		Path:        objectPath(oid),
		ContentType: "application/octet-stream",
		New:         true,
		Digest:      blob.Digest(oid),
	}, r.Body)
	switch {
	case err == nil || errors.Is(err, core.ErrExists):
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, core.ErrDigestMismatch):
		http.Error(w, "the content does not hash to "+oid, http.StatusBadRequest)
	default:
		svc.WriteError(w, r, err)
	}
}

// writeJSON answers v as a Git LFS document.
func writeJSON(
	w http.ResponseWriter,
	status int,
	v any,
) {
	w.Header().Set("Content-Type", mediaType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
