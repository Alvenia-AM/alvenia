// SPDX-License-Identifier: EUPL-1.2

// Package helm serves Helm chart repositories: helm repo add reads index.yaml, helm pull the charts it lists.
//
// A hosted repository keeps each chart at <name>-<version>.tgz, uploaded by PUT as curl --upload-file does, and
// the chart's Chart.yaml as the asset's attributes. Its index.yaml is computed from those attributes when read,
// so a deleted or cleaned up chart never lingers in it. A proxy caches its remote's index.yaml, revalidated after
// the repository's metadata max age, and rewrites the chart links under the remote into relative ones, which the
// proxy then fetches and caches; a chart hosted elsewhere keeps its absolute link and is downloaded from there by
// the client. A group merges the indexes of its hosted and proxy repositories, the first one listing a version
// winning.
//
// A chart version never changes once uploaded: uploading one that exists is refused.
package helm

import (
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// indexPath is the repository index every Helm client reads first.
const indexPath = "index.yaml"

// Format is the Helm format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
)

func (Format) Name() string {
	return "helm"
}

// MaxUpload is the 20 MiB a chart archive rarely comes near, ChartMuseum's default limit.
func (Format) MaxUpload() int64 {
	return 20 << 20
}

// Mutable is true for the index only: a chart version never changes.
func (Format) Mutable(
	p string,
) bool {
	return p == indexPath
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/") == indexPath && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			serveIndex(w, r, repo, svc)
			return
		}
		files.ServeHTTP(w, r)
	})
}
