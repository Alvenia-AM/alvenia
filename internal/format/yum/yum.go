// SPDX-License-Identifier: EUPL-1.2

// Package yum serves RPM package repositories as dnf and yum read them: repodata/repomd.xml, signed in
// repodata/repomd.xml.asc, then the primary, filelists and other metadata it lists, then the packages.
//
// A hosted repository receives an .rpm by PUT, reads its header and keeps what the metadata says of it as the
// asset's attributes, at Packages/<first letter>/<name>-<version>-<release>.<arch>.rpm, once. Its metadata is
// computed from those attributes when read, so a deleted or cleaned up package leaves it at once, and
// repomd.xml is signed with the repository's key, whose public part clients import from public.key. A proxy
// passes its remote's metadata and signatures on, revalidated after the repository's metadata max age. A
// group is not offered, for the reason APT offers none.
package yum

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Format is the Yum format.
type Format struct{}

var (
	_ core.Format    = Format{}
	_ core.Signer    = Format{}
	_ core.Ungrouped = Format{}
)

func (Format) Name() string {
	return "yum"
}

func (Format) SignsIndexes() {}

func (Format) Ungrouped() {}

// Mutable is true for the metadata under repodata/: a package never changes.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasPrefix(p, "repodata/")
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
		name, metadata := strings.CutPrefix(p, "repodata/")
		switch {
		case repo.Type == meta.Hosted && read && p == "public.key":
			svc.ServePublicKey(w, r, repo)
		case repo.Type == meta.Hosted && read && metadata:
			serveRepodata(w, r, repo, svc, name)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// upload stores an .rpm at the path its header gives; a path sent is either that one or a bare file name.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	if !strings.HasSuffix(p, ".rpm") {
		http.Error(w, "not an .rpm: upload <name>-<version>-<release>.<arch>.rpm", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, ".rpm", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	pkg, err := readRPM(spooled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	target := "Packages/" + strings.ToLower(pkg.Name[:1]) + "/" + pkg.fileName()
	if strings.Contains(p, "/") && p != target {
		http.Error(w, "the package "+pkg.fileName()+" goes to "+target, http.StatusBadRequest)
		return
	}
	attributes, err := json.Marshal(pkg)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	version := pkg.Version + "-" + pkg.Release
	if pkg.Epoch != "0" {
		version = pkg.Epoch + ":" + version
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        target,
		ContentType: "application/x-rpm",
		Component:   &meta.ComponentKey{Name: pkg.Name, Version: version},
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
