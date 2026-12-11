// SPDX-License-Identifier: EUPL-1.2

// Package swift serves Swift package registries as SwiftPM reads them (SE-0292): /{scope}/{name} lists a
// package's releases, /{scope}/{name}/{version} describes one, then its Package.swift and its source archive
// /{scope}/{name}/{version}.zip; every answer carries Content-Version: 1, and an error is a problem details
// object. Scopes and names are case-insensitive, so they are kept lowercase, the identifier as published.
//
// A hosted repository receives a release by PUT, as swift package-registry publish sends it: a multipart form
// of the source archive, and optionally its metadata and signatures, once per version. It keeps the archive and,
// as its attributes, the release's description, its manifests and its checksum, so a list, a release and a
// manifest are answered from the database; Alvenia validates no repository ownership, so it maps no URL to an
// identifier. A proxy relays a remote registry with the media types it asks for; a group merges the releases
// of its members, any other answer coming from the first member holding it.
package swift

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Name is the format's name.
const Name = "swift"

var (
	// validScope is a scope: alphanumerics, single hyphens inside, 39 characters at most (checked apart).
	validScope = regexp.MustCompile(`^[a-zA-Z0-9](?:-?[a-zA-Z0-9])*$`)
	// validName is a package name: alphanumerics, single hyphens or underscores inside, 100 characters at most.
	validName = regexp.MustCompile(`^[a-zA-Z0-9](?:[-_]?[a-zA-Z0-9])*$`)
	// validVersion is a semantic version.
	validVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	// versionedManifest is a manifest for a version of Swift, such as Package@swift-5.7.swift.
	versionedManifest = regexp.MustCompile(`^Package@swift-([0-9]+(?:\.[0-9]+){0,2})\.swift$`)
)

// Format is the Swift format.
type Format struct{}

var (
	_ core.Format  = Format{}
	_ core.Fetcher = Format{}
	_ core.Reader  = Format{}
)

func (Format) Name() string {
	return Name
}

// Reads is true for swift package-registry login, a POST that checks credentials and writes nothing.
func (Format) Reads(
	r *http.Request,
) bool {
	return r.URL.Path == "/login"
}

// Mutable is true for what a new release changes: a package's list of releases.
func (Format) Mutable(
	p string,
) bool {
	k, ok := parsePath(p)
	return ok && k.kind == releases
}

// kind is what a path asks for.
type kind int

const (
	releases kind = iota
	release
	manifest
	sourceArchive
)

// target is a parsed path: the package, its version and what of it is asked.
type target struct {
	kind    kind
	scope   string
	name    string
	version string
}

// id is the package's identifier as SwiftPM writes it.
func (t target) id() string {
	return t.scope + "." + t.name
}

// key is where the package's files are, lowercase as scopes and names compare.
func (t target) key() string {
	return strings.ToLower(t.scope + "/" + t.name)
}

// archivePath is where a release's source archive is kept.
func (t target) archivePath() string {
	return t.key() + "/" + t.version + ".zip"
}

// parsePath reads {scope}/{name}[.json], {scope}/{name}/{version}[.json], {scope}/{name}/{version}/Package.swift
// and {scope}/{name}/{version}.zip; false for anything else.
func parsePath(
	p string,
) (target, bool) {
	parts := strings.Split(p, "/")
	if len(parts) < 2 || len(parts) > 4 {
		return target{}, false
	}
	t := target{scope: parts[0], name: strings.TrimSuffix(parts[1], ".json")}
	switch len(parts) {
	case 2:
		t.kind = releases
	case 3:
		t.kind = release
		t.version = strings.TrimSuffix(parts[2], ".json")
		if v, zip := strings.CutSuffix(parts[2], ".zip"); zip {
			t.kind, t.version = sourceArchive, v
		}
	case 4:
		t.kind, t.version = manifest, parts[2]
		if parts[3] != "Package.swift" {
			return target{}, false
		}
	}
	if len(parts) > 2 && t.name != parts[1] {
		return target{}, false
	}
	ok := len(t.scope) <= 39 && validScope.MatchString(t.scope) && len(t.name) <= 100 && validName.MatchString(t.name)
	return t, ok && (t.kind == releases || validVersion.MatchString(t.version))
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Version", "1")
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if p == "login" {
			login(w, r)
			return
		}
		if p == "identifiers" && read {
			identifiers(w, r)
			return
		}
		t, ok := parsePath(p)
		switch {
		case !ok:
			problem(w, http.StatusNotFound, "not a path of the Swift package registry")
		case t.kind == release && r.Method == http.MethodPut:
			publish(w, r, repo, svc, t)
		case !read:
			w.Header().Set("Allow", "GET, HEAD")
			problem(w, http.StatusMethodNotAllowed, "method not allowed")
		case t.kind == releases:
			listReleases(w, r, repo, svc, t)
		case t.kind == release:
			describeRelease(w, r, repo, svc, t)
		case t.kind == manifest:
			serveManifest(w, r, repo, svc, t)
		default:
			serveArchive(w, r, repo, svc, t)
		}
	})
}

// login answers swift package-registry login: credentials Dispatch accepted are good, none is a 401.
func login(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Header.Get("Authorization") == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="Alvenia"`)
		problem(w, http.StatusUnauthorized, "log in with your user name and a token")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// problem answers an error as the registry specification has it, a problem details object.
func problem(
	w http.ResponseWriter,
	status int,
	detail string,
) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Content-Language", "en")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"detail": detail})
}

// writeErr answers a core error: what no member holds as a problem, anything else as the service does.
func writeErr(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	err error,
	what string,
) {
	if isNotFound(err) {
		problem(w, http.StatusNotFound, what+" not found")
		return
	}
	svc.WriteError(w, r, err)
}
