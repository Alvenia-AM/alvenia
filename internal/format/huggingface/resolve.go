// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"io"
	"net/http"
	"strconv"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// resolve serves a file of a revision with what the client reads of it: the revision's hash, the SHA-256 and the
// size of the content, and, for a Xet file, its Xet hash and where to get a token reading it through Xet. A HEAD
// of a proxy's large file says so without fetching it; its content is fetched on the first GET, or when a Xet
// client asks how to rebuild it.
func (h hub) resolve(
	w http.ResponseWriter,
	r *http.Request,
	route fileRoute,
) {
	ctx := r.Context()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v, err := h.view(ctx, route.project, route.rev)
	if err != nil {
		h.fail(w, r, err, revisionCode(err))
		return
	}
	w.Header().Set("X-Repo-Commit", v.hash)
	e, err := v.file(route.path)
	if err != nil {
		h.fail(w, r, err, "EntryNotFound")
		return
	}
	digest := blob.Digest(e.Oid)
	if v.holder.Type == meta.Proxy {
		digest = e.digest()
		if digest == "" || r.Method == http.MethodGet {
			if digest, err = (proxyHub{hub{repo: v.holder, svc: h.svc}}).content(ctx, v, e); err != nil {
				h.fail(w, r, err, "EntryNotFound")
				return
			}
		}
	}
	etag := `"` + string(digest) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Linked-Etag", etag)
	w.Header().Set("X-Linked-Size", strconv.FormatInt(e.Size, 10))
	w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	if e.XetHash != "" {
		w.Header().Set("X-Xet-Hash", e.XetHash)
		w.Header().Set("Link", "<"+h.endpoint(r)+"/"+apiPath(v.project, "xet-read-token", v.hash)+`>; rel="xet-auth"`)
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	body, err := h.svc.OpenContent(ctx, v.holder, digest)
	if err != nil {
		h.fail(w, r, err, "EntryNotFound")
		return
	}
	defer func() {
		_ = body.Close()
	}()
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, body)
}
