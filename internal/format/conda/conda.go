// SPDX-License-Identifier: EUPL-1.2

// Package conda serves conda channels: conda and mamba read <subdir>/repodata.json, subdir being a platform
// such as linux-64 or noarch, then download the packages it lists, <subdir>/<name>-<version>-<build> with
// .conda or .tar.bz2.
//
// A hosted channel receives packages by PUT at that path, each once, and keeps their info/index.json as the
// asset's attributes, from which repodata.json is computed when read, with each package's sha256 and size. A
// proxy, of conda-forge in the quick start, passes its remote's repodata on as it is, its compressed forms
// included, without reading it: conda-forge's runs to hundreds of MiB. A group streams the repodata of each of
// its channels into one, the first listing a file winning; it serves no compressed form, conda then reading
// repodata.json. md5, optional, is not listed for a hosted package.
package conda

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	repodata = "repodata.json"
	// tarBz2 and condaExt are the two package forms, listed under "packages" and "packages.conda".
	tarBz2   = ".tar.bz2"
	condaExt = ".conda"
)

var (
	validSubdir = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9_]+)?$`)
	// mutableFiles are the indexes of a subdir, revalidated by a proxy.
	mutableFiles = map[string]bool{
		repodata: true, repodata + ".zst": true, repodata + ".bz2": true,
		"current_repodata.json": true, "repodata_from_packages.json": true, "channeldata.json": true,
	}
)

// Format is the conda format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
)

func (Format) Name() string {
	return "conda"
}

// MaxUpload is 2 GiB: a few packages, CUDA ones among them, are that large.
func (Format) MaxUpload() int64 {
	return 2 << 30
}

// Mutable is true for the indexes of a channel or of a subdir: a package never changes.
func (Format) Mutable(
	p string,
) bool {
	return mutableFiles[p[strings.LastIndex(p, "/")+1:]]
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
		subdir, file, _ := strings.Cut(p, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		// A proxy passes every index on, as its remote serves it.
		case !read || repo.Type == meta.Proxy || !mutableFiles[file]:
			files.ServeHTTP(w, r)
		case file == repodata && validSubdir.MatchString(subdir):
			serveRepodata(w, r, repo, svc, subdir)
		default:
			http.NotFound(w, r)
		}
	})
}

// upload stores a package at <subdir>/<file>, file naming it as its info/index.json does.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	subdir, file, _ := strings.Cut(p, "/")
	if !validSubdir.MatchString(subdir) || strings.Contains(file, "/") || !isPackage(file) {
		http.Error(w, "a package goes to <subdir>/<name>-<version>-<build>.conda or .tar.bz2", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, "package", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	index, err := readIndex(spooled, file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if err := index.check(subdir, file); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/octet-stream",
		Component:   &meta.ComponentKey{Name: index.Name, Version: index.Version + "-" + index.Build},
		Attributes:  index.raw,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "package already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// isPackage reports whether file is named as one of the two package forms.
func isPackage(
	file string,
) bool {
	return strings.HasSuffix(file, tarBz2) || strings.HasSuffix(file, condaExt)
}

// packageIndex is what a channel checks of a package's info/index.json; raw keeps all of it for repodata.
type packageIndex struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Build   string `json:"build"`
	Subdir  string `json:"subdir"`
	raw     json.RawMessage
}

// check refuses a package whose index.json names another file or another subdir than the one it is sent to.
func (i packageIndex) check(
	subdir string,
	file string,
) error {
	// Only the extension the file has is removed: a.conda.tar.bz2 keeps its .conda.
	stem, ok := strings.CutSuffix(file, tarBz2)
	if !ok {
		stem = strings.TrimSuffix(file, condaExt)
	}
	if i.Name == "" || i.Version == "" || i.Build == "" || stem != i.Name+"-"+i.Version+"-"+i.Build {
		return fmt.Errorf("the info/index.json names %s-%s-%s, not %s", i.Name, i.Version, i.Build, stem)
	}
	if i.Subdir == "" {
		return errors.New("the info/index.json names no subdir, as conda-build writes since its version 3")
	}
	if i.Subdir != subdir {
		return fmt.Errorf("the package is for subdir %s, not %s", i.Subdir, subdir)
	}
	return nil
}
