// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// upload is a blob being received in chunks, bound to the repository and image that started it; its
// bytes are spooled in the file named after its id.
type upload struct {
	RepositoryID int64
	Image        string
}

func (f *Format) session(
	id string,
	repo meta.Repository,
	image string,
) (upload, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	return u, ok && u.RepositoryID == repo.ID && u.Image == image
}

func (f *Format) end(
	id string,
) {
	f.mu.Lock()
	_, ok := f.uploads[id]
	delete(f.uploads, id)
	f.mu.Unlock()
	if ok {
		_ = f.spool.Remove(id)
	}
}

func uploadLocation(
	repo meta.Repository,
	image string,
	id string,
) string {
	return registryPath(repo, image+"/blobs/uploads/"+id)
}

// upload runs the chunked upload protocol: POST starts (or, with ?digest=, completes in one request),
// PATCH appends, PUT ?digest= appends the last bytes and stores the blob, DELETE cancels.
func (f *Format) upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	if r.Method == http.MethodPost && rt.Ref == "" {
		f.start(w, r, repo, svc, rt)
		return
	}
	if _, ok := f.session(rt.Ref, repo, rt.Image); !ok {
		fail(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "unknown upload")
		return
	}
	limit := svc.UploadLimit(repo)
	switch r.Method {
	case http.MethodPatch:
		size, err := f.appendTo(rt.Ref, r.Body, limit)
		if err != nil {
			f.refuse(w, r, svc, rt.Ref, err)
			return
		}
		progress(w, repo, rt.Image, rt.Ref, size, http.StatusAccepted)
	case http.MethodPut:
		if _, err := f.appendTo(rt.Ref, r.Body, limit); err != nil {
			f.refuse(w, r, svc, rt.Ref, err)
			return
		}
		f.complete(w, r, repo, svc, rt.Image, rt.Ref, r.URL.Query().Get("digest"))
		f.end(rt.Ref)
	case http.MethodGet:
		size, err := f.appendTo(rt.Ref, http.NoBody, limit)
		if err != nil {
			f.refuse(w, r, svc, rt.Ref, err)
			return
		}
		progress(w, repo, rt.Image, rt.Ref, size, http.StatusNoContent)
	case http.MethodDelete:
		f.end(rt.Ref)
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "unsupported upload operation")
	}
}

func (f *Format) start(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	q := r.URL.Query()
	if q.Has("mount") && mount(w, r, repo, svc, rt.Image, q.Get("mount"), q.Get("from")) {
		return
	}
	id, err := newID()
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	size, err := f.appendTo(id, r.Body, svc.UploadLimit(repo))
	if err != nil {
		f.refuse(w, r, svc, id, err)
		return
	}
	if digest := r.URL.Query().Get("digest"); digest != "" {
		f.complete(w, r, repo, svc, rt.Image, id, digest)
		_ = f.spool.Remove(id)
		return
	}
	f.mu.Lock()
	f.uploads[id] = upload{RepositoryID: repo.ID, Image: rt.Image}
	f.mu.Unlock()
	progress(w, repo, rt.Image, id, size, http.StatusAccepted)
}

// mount stores in image the blob digest of the image from, named as a client names it,
// <organization>/<repository>/<image>, when the caller may read it: the client then sends nothing. It reports
// false when the blob is not mounted, for the upload to start as usual, as the distribution spec has it.
func mount(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	image string,
	digest string,
	from string,
) bool {
	org, rest, _ := strings.Cut(from, "/")
	name, fromImage, _ := strings.Cut(rest, "/")
	if !validDigest(digest) || !validImage(fromImage) {
		return false
	}
	source, err := svc.ReadableRepository(r, org, name, Name)
	if err != nil {
		return false
	}
	c, err := svc.Get(r.Context(), source, blobPath(fromImage, digest))
	if err != nil {
		return false
	}
	defer func() {
		_ = c.Body.Close()
	}()
	// A blob past the repository's limit is not mounted either: an upload of it would be refused.
	if c.Asset.Size > svc.UploadLimit(repo) {
		return false
	}
	layer := core.Upload{Path: blobPath(image, digest), ContentType: "application/octet-stream"}
	if _, err := svc.Store(r.Context(), repo, layer, c.Body); err != nil {
		svc.WriteError(w, r, err)
		return true
	}
	w.Header().Set("Location", registryPath(repo, blobPath(image, digest)))
	w.Header().Set(digestHeader, digest)
	w.WriteHeader(http.StatusCreated)
	return true
}

// refuse answers a failed append; an upload past the repository's limit is given up, its bytes deleted.
func (f *Format) refuse(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	id string,
	err error,
) {
	if core.TooLarge(err) {
		// end forgets a session in progress; an upload refused at its first request has none, only bytes.
		f.end(id)
		_ = f.spool.Remove(id)
	}
	svc.WriteError(w, r, err)
}

// progress reports an upload in progress: where to send the next chunk and what was received.
func progress(
	w http.ResponseWriter,
	repo meta.Repository,
	image string,
	id string,
	size int64,
	status int,
) {
	w.Header().Set("Location", uploadLocation(repo, image, id))
	w.Header().Set("Docker-Upload-UUID", id)
	w.Header().Set("Range", "0-"+strconv.FormatInt(max(size-1, 0), 10))
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

// appendTo adds r to the spool file of upload id, creating it, and returns the new size.
func (f *Format) appendTo(
	id string,
	r io.Reader,
	limit int64,
) (int64, error) {
	fh, err := f.spool.OpenFile(id, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open upload: %w", err)
	}
	fi, err := fh.Stat()
	if err != nil {
		_ = fh.Close()
		return 0, fmt.Errorf("read upload: %w", err)
	}
	// The limit holds for the whole layer, chunks included: one byte past it gives the upload up. The room left is
	// capped so that adding that byte never overflows, whatever the limit.
	room := min(limit-fi.Size(), math.MaxInt64-1)
	n, err := io.Copy(fh, io.LimitReader(r, room+1))
	if err != nil {
		_ = fh.Close()
		return 0, fmt.Errorf("receive upload: %w", err)
	}
	if err := fh.Close(); err != nil {
		return 0, fmt.Errorf("close upload: %w", err)
	}
	if n > room {
		return 0, fmt.Errorf("layer upload past %d bytes: %w", limit, core.ErrTooLarge)
	}
	return fi.Size() + n, nil
}

// complete checks the received bytes against the digest the client announced, then stores the blob.
func (f *Format) complete(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	image string,
	id string,
	digest string,
) {
	if !validDigest(digest) {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "a sha256 digest is required")
		return
	}
	fh, err := f.spool.Open(id)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	defer func() {
		_ = fh.Close()
	}()
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if got := digestPrefix + hex.EncodeToString(h.Sum(nil)); got != digest {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "received content has digest "+got)
		return
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	layer := core.Upload{Path: blobPath(image, digest), ContentType: "application/octet-stream"}
	if _, err := svc.Store(r.Context(), repo, layer, fh); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Location", registryPath(repo, blobPath(image, digest)))
	w.Header().Set(digestHeader, digest)
	w.WriteHeader(http.StatusCreated)
}
