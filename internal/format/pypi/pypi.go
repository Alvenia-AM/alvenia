// SPDX-License-Identifier: EUPL-1.2

// Package pypi serves the Python package index protocols pip installs from and twine uploads to.
//
// Clients read the Simple Repository API (PEP 503): /simple/<project>/ lists a
// project's files with their sha256. A hosted repository builds that page from
// its assets, the files living at packages/<project>/<version>/<file>. A proxy
// caches the remote's page and revalidates it after the repository's metadata
// max age; the page is rewritten when served so its links point at the
// repository, a remote file at https://<host>/<path> becoming
// packages/<host>/<path>, which the proxy fetches back from that host. Only the
// remote's own host and files.pythonhosted.org, where pypi.org keeps its files,
// are fetched that way, so a remote page cannot steer the proxy elsewhere.
//
// Files never change once uploaded; uploading one that exists is refused, as
// PyPI does.
package pypi

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// simplePrefix starts the path of a project page.
	simplePrefix = "simple/"
	// packagesPrefix starts the path of a distribution file.
	packagesPrefix = "packages/"
)

// Format is the PyPI format.
type Format struct{}

var (
	_ core.Format  = Format{}
	_ core.Fetcher = Format{}
)

func (Format) Name() string {
	return "pypi"
}

// MaxUpload is the 100 MiB limit of pypi.org.
func (Format) MaxUpload() int64 {
	return 100 << 20
}

// Mutable is true for a project page, false for a file.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasPrefix(p, simplePrefix)
}

var separators = regexp.MustCompile(`[-_.]+`)

// normalize is the project name normalization of PEP 503.
func normalize(
	name string,
) string {
	return strings.ToLower(separators.ReplaceAllString(name, "-"))
}

// validProject accepts the project names of PEP 508: letters, digits and separators, alphanumeric at both ends.
var validProject = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

func (f Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case p == "" && r.Method == http.MethodPost:
			upload(w, r, repo, svc)
		case read && strings.HasPrefix(p, simplePrefix):
			routeProject(w, r, repo, svc, strings.TrimSuffix(strings.TrimPrefix(p, simplePrefix), "/"))
		case read && strings.HasPrefix(p, packagesPrefix):
			serveFile(w, r, repo, svc, p)
		default:
			http.NotFound(w, r)
		}
	})
}

// routeProject serves a project page, sending a name that is not normalized to its canonical URL.
func routeProject(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	project string,
) {
	if !validProject.MatchString(project) {
		http.NotFound(w, r)
		return
	}
	if project != normalize(project) {
		http.Redirect(w, r, core.Address(repo.Organization, repo.Name)+simplePrefix+normalize(project)+"/", http.StatusMovedPermanently)
		return
	}
	serveProject(w, r, repo, svc, project)
}

func serveFile(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	clean, err := core.CleanPath(p)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	c, err := svc.Get(r.Context(), repo, clean)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	svc.ServeContent(w, r, c)
}
