// SPDX-License-Identifier: EUPL-1.2

// Package raw serves arbitrary files at arbitrary paths: GET, HEAD, PUT and DELETE.
package raw

import (
	"mime"
	"net/http"
	"path"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Format is the raw format.
type Format struct{}

var _ core.Format = Format{}

func (Format) Name() string {
	return "raw"
}

// Mutable is always true: nothing tells a released raw file from one that changes in place,
// so a proxy revalidates every file after the repository's max age.
func (Format) Mutable(
	_ string,
) bool {
	return true
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		if _, err := svc.Store(r.Context(), repo, core.Upload{Path: p, ContentType: contentType(r, p)}, r.Body); err != nil {
			svc.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
}

// contentType keeps the type the client sent, else guesses it from the extension.
func contentType(
	r *http.Request,
	p string,
) string {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return mime.TypeByExtension(path.Ext(p))
}
