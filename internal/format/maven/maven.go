// SPDX-License-Identifier: EUPL-1.2

// Package maven serves the Maven 2 repository layout that mvn and Gradle deploy to and resolve from.
//
// A hosted repository enforces the strict layout and refuses to redeploy a
// release: once a release file is published it never changes, which is what lets
// proxies and builds cache it for good. Snapshots and maven-metadata.xml files
// are rewritten at every deployment, so a proxy revalidates them after the
// repository's metadata max age. Each file belongs to the component of its
// group, artifact and version, checksum files included.
package maven

import (
	"net/http"
	"path"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Format is the Maven 2 format.
type Format struct{}

var _ core.Format = Format{}

func (Format) Name() string {
	return "maven2"
}

func (Format) Mutable(
	p string,
) bool {
	c, err := parse(p)
	return err != nil || c.Metadata || c.Snapshot
}

// Handler serves the files of repo; a group merges the maven-metadata.xml of its members instead of serving the
// first one's.
func (f Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		f.deploy(w, r, repo, svc, p)
	})
	if repo.Type != meta.Group {
		return files
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := core.CleanPath(strings.TrimPrefix(r.URL.Path, "/"))
		if err == nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) && path.Base(stripChecksum(p)) == metadataFile {
			serveMetadata(w, r, repo, svc, p)
			return
		}
		files.ServeHTTP(w, r)
	})
}

func (Format) deploy(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	c, err := parse(p)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !c.Metadata && !c.Snapshot {
		exists, err := svc.Exists(r.Context(), repo, p)
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		if exists {
			http.Error(w, "release "+p+" is already deployed and cannot change", http.StatusBadRequest)
			return
		}
	}
	file := core.Upload{Path: p, ContentType: contentType(p), Component: c.Component}
	if _, err := svc.Store(r.Context(), repo, file, r.Body); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// contentType names the files Maven exchanges; the standard library knows few of them.
func contentType(
	p string,
) string {
	if stripChecksum(p) != p {
		return "text/plain"
	}
	switch path.Ext(p) {
	case ".pom", ".xml":
		return "application/xml"
	case ".jar", ".war", ".ear":
		return "application/java-archive"
	default:
		return "application/octet-stream"
	}
}
