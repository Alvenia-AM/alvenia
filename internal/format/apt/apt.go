// SPDX-License-Identifier: EUPL-1.2

// Package apt serves Debian package repositories as apt reads them: dists/<distribution>/InRelease, or Release
// and Release.gpg, then <component>/binary-<architecture>/Packages(.gz) under it, then the packages in pool/.
//
// A hosted repository receives a .deb by PUT, naming its distribution in ?distribution= and its component in
// ?component=, main by default. It reads the package's control file, keeps it as the asset's attributes and
// stores the file at pool/<distribution>/<component>/<prefix>/<source>/<package>_<version>_<architecture>.deb,
// once. Its indexes are computed from those attributes when read, so a deleted or cleaned up package leaves
// them at once, and signed with the repository's key, whose public part clients import from public.key. A
// package of architecture all is listed with every architecture, as Debian lists it.
//
// A proxy passes its remote's indexes and signatures on, cached and revalidated after the repository's metadata
// max age: clients trust the remote's own key. A group is not offered: it would recompute and sign the whole of
// a distribution such as Debian's, hundreds of MB, at every change of a member.
package apt

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// validName is a distribution or component name, a single path segment.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)

// Format is the APT format.
type Format struct{}

var (
	_ core.Format    = Format{}
	_ core.Signer    = Format{}
	_ core.Ungrouped = Format{}
)

func (Format) Name() string {
	return "apt"
}

func (Format) SignsIndexes() {}

func (Format) Ungrouped() {}

// Mutable is true for the indexes under dists/: a package in pool/ never changes.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasPrefix(p, "dists/")
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case repo.Type == meta.Hosted && read && p == "public.key":
			svc.ServePublicKey(w, r, repo)
		case repo.Type == meta.Hosted && read && strings.HasPrefix(p, "dists/"):
			serveDists(w, r, repo, svc, p)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// upload stores a .deb in the distribution and component its query names, at the path its control file gives;
// a path sent is either that one or a bare file name.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	query := r.URL.Query()
	distribution, component := query.Get("distribution"), query.Get("component")
	if component == "" {
		component = "main"
	}
	if !validName.MatchString(distribution) || !validName.MatchString(component) {
		http.Error(w, "name the distribution of the package, and its component if not main: ?distribution=bookworm&component=main", http.StatusBadRequest)
		return
	}
	if !strings.HasSuffix(p, ".deb") {
		http.Error(w, "not a .deb: upload <package>_<version>_<architecture>.deb", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, ".deb", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	c, err := readControl(spooled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	target := poolPath(distribution, component, c)
	if strings.Contains(p, "/") && p != target {
		http.Error(w, "the package "+c.get("Package")+" "+c.get("Version")+" goes to "+target, http.StatusBadRequest)
		return
	}
	attributes, err := json.Marshal(stored{
		Distribution: distribution,
		Component:    component,
		Architecture: c.get("Architecture"),
		Control:      c.paragraph(),
	})
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        target,
		ContentType: "application/vnd.debian.binary-package",
		Component:   &meta.ComponentKey{Name: c.get("Package"), Version: c.get("Version")},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "package already exists: "+target, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.Header().Set("Location", target)
		w.WriteHeader(http.StatusCreated)
	}
}

// poolPath is where a package goes, laid out as Debian's pool: pool/<distribution>/<component>/<prefix>/<source>/
// <package>_<version>_<architecture>.deb, the prefix being the source's first letter, or lib and the next one,
// and the version without its epoch, as dpkg names the file.
func poolPath(
	distribution string,
	component string,
	c control,
) string {
	source := c.source()
	prefix := source[:1]
	if strings.HasPrefix(source, "lib") && len(source) > 3 {
		prefix = source[:4]
	}
	version := c.get("Version")
	if _, rest, epoch := strings.Cut(version, ":"); epoch {
		version = rest
	}
	return poolPrefix(distribution) + component + "/" + prefix + "/" + source + "/" +
		c.get("Package") + "_" + version + "_" + c.get("Architecture") + ".deb"
}
