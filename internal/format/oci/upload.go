// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func uploadLocation(
	repo meta.Repository,
	image string,
	id string,
) string {
	return registryPath(repo, image+"/blobs/uploads/"+id)
}

// upload runs the chunked upload protocol: POST starts (or, with ?digest=, completes in one request),
// PATCH appends, PUT ?digest= appends the last bytes and stores the blob, DELETE cancels. An upload in
// progress lives in the database and the blob store, so any instance continues it.
func (f *Format) upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	if r.Method == http.MethodPost && rt.Ref == "" {
		start(w, r, repo, svc, rt)
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodPatch:
		size, err := svc.AppendUpload(ctx, repo, rt.Image, rt.Ref, r.Body)
		if err != nil {
			refuse(w, r, repo, svc, rt, err)
			return
		}
		progress(w, repo, rt.Image, rt.Ref, size, http.StatusAccepted)
	case http.MethodPut:
		if r.ContentLength != 0 {
			if _, err := svc.AppendUpload(ctx, repo, rt.Image, rt.Ref, r.Body); err != nil {
				refuse(w, r, repo, svc, rt, err)
				return
			}
		}
		complete(w, r, repo, svc, rt.Image, r.URL.Query().Get("digest"), func(layer core.Upload) error {
			_, err := svc.FinishUpload(ctx, repo, rt.Image, rt.Ref, layer)
			return err
		})
	case http.MethodGet:
		size, err := svc.UploadSize(ctx, repo, rt.Image, rt.Ref)
		if err != nil {
			answer(w, r, svc, err)
			return
		}
		progress(w, repo, rt.Image, rt.Ref, size, http.StatusNoContent)
	case http.MethodDelete:
		if err := svc.CancelUpload(ctx, repo, rt.Image, rt.Ref); err != nil {
			answer(w, r, svc, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "unsupported upload operation")
	}
}

// start mounts a blob, stores one sent whole with ?digest=, or opens an upload in chunks.
func start(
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
	if q.Has("digest") {
		complete(w, r, repo, svc, rt.Image, q.Get("digest"), func(layer core.Upload) error {
			_, err := svc.Store(r.Context(), repo, layer, r.Body)
			return err
		})
		return
	}
	token, err := svc.StartUpload(r.Context(), repo, rt.Image)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	var size int64
	if r.ContentLength != 0 {
		if size, err = svc.AppendUpload(r.Context(), repo, rt.Image, token, r.Body); err != nil {
			refuse(w, r, repo, svc, route{Image: rt.Image, Ref: token}, err)
			return
		}
	}
	progress(w, repo, rt.Image, token, size, http.StatusAccepted)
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

// refuse answers a failed append; an upload past the repository's limit is given up.
func refuse(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
	err error,
) {
	if core.TooLarge(err) {
		_ = svc.CancelUpload(r.Context(), repo, rt.Image, rt.Ref)
	}
	answer(w, r, svc, err)
}

// answer reports a failed upload operation, an unknown upload as the distribution spec names it.
func answer(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	err error,
) {
	if errors.Is(err, core.ErrNotFound) {
		fail(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "unknown upload")
		return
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

// complete stores a blob with store, refused unless its content has the digest the client announced.
func complete(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	image string,
	digest string,
	store func(core.Upload) error,
) {
	if !validDigest(digest) {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "a sha256 digest is required")
		return
	}
	layer := core.Upload{Path: blobPath(image, digest), ContentType: "application/octet-stream",
		Digest: blob.Digest(strings.TrimPrefix(digest, digestPrefix))}
	err := store(layer)
	if errors.Is(err, core.ErrDigestMismatch) {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "received content does not have digest "+digest)
		return
	}
	if err != nil {
		answer(w, r, svc, err)
		return
	}
	w.Header().Set("Location", registryPath(repo, blobPath(image, digest)))
	w.Header().Set(digestHeader, digest)
	w.WriteHeader(http.StatusCreated)
}
