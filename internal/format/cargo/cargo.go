// SPDX-License-Identifier: EUPL-1.2

// Package cargo serves Rust crate registries by Cargo's sparse protocol: cargo reads config.json, then each
// crate's index file, one JSON line per version, at the path its name gives (3/s/syn, se/rd/serde), and
// downloads a version from api/v1/crates/<name>/<version>/download.
//
// A hosted registry receives a version by cargo publish, a PUT of api/v1/crates/new, once, keeps the .crate at
// its download path and its index line as the asset's attributes, from which the index files are computed. A
// proxy, of crates.io in the quick start, caches its remote's index files and crates, a crate fetched from the
// download address its remote's config.json gives. A group merges the index files of its registries, the first
// listing a version winning. Yanking is not served.
package cargo

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	configPath = "config.json"
	crates     = "api/v1/crates/"
	publish    = crates + "new"
)

var (
	// validName is the rule crates.io sets: a letter, then letters, digits, dashes or underscores, 64 at most.
	validName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	// checksum is a crate's SHA-256, as an index line writes it.
	checksum = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// validVersion is a whole SemVer 2.0.0 version, as cargo requires: three numbers, a prerelease and build
	// metadata both optional.
	validVersion = regexp.MustCompile(`^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
)

// Format is the Cargo format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
	_ core.Fetcher     = Format{}
)

func (Format) Name() string {
	return "cargo"
}

// MaxUpload is crates.io's 10 MiB limit on a crate, with room for its metadata.
func (Format) MaxUpload() int64 {
	return 11 << 20
}

// Mutable is true for config.json and the index files: a crate never changes.
func (Format) Mutable(
	p string,
) bool {
	return !strings.HasPrefix(p, crates)
}

// prefix is the folder the sparse index keeps a crate in: 1, 2, 3/<first letter> or <first two>/<next two>.
func prefix(
	name string,
) string {
	switch len(name) {
	case 1, 2:
		return strconv.Itoa(len(name))
	case 3:
		return "3/" + name[:1]
	default:
		return name[:2] + "/" + name[2:4]
	}
}

// indexPath is where the sparse index keeps a crate's versions, lowercased.
func indexPath(
	name string,
) string {
	return strings.ToLower(prefix(name) + "/" + name)
}

// downloadPath is where a version's .crate is kept and downloaded from.
func downloadPath(
	name string,
	version string,
) string {
	return crates + strings.ToLower(name) + "/" + version + "/download"
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, _ string) {
		// What the file handler serves at a crate's path, as it answers any other method.
		w.Header().Set("Allow", "GET, HEAD, DELETE")
		http.Error(w, "cargo publishes to api/v1/crates/new", http.StatusMethodNotAllowed)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case p == publish && r.Method == http.MethodPut:
			publishCrate(w, r, repo, svc)
		case read && p == configPath:
			serveConfig(w, r, repo)
		case read && !strings.HasPrefix(p, crates):
			serveIndex(w, r, repo, svc, p)
		default:
			// Cargo names a crate as published, a download or a deletion alike; Alvenia keeps it lowercased.
			if rest, ok := strings.CutPrefix(p, crates); ok {
				if name, tail, found := strings.Cut(rest, "/"); found {
					r = r.Clone(r.Context())
					r.URL.Path = "/" + crates + strings.ToLower(name) + "/" + tail
					r.URL.RawPath = ""
				}
			}
			files.ServeHTTP(w, r)
		}
	})
}

// serveConfig answers config.json: where cargo downloads crates and publishes them, and whether it must send
// its token for reads too.
func serveConfig(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
) {
	base := strings.TrimSuffix(core.BaseURL(r)+core.Address(repo.Organization, repo.Name), "/")
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"dl":            base + "/" + strings.TrimSuffix(crates, "/"),
		"api":           base,
		"auth-required": !repo.AnonymousRead,
	})
}
