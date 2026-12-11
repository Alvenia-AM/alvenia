// SPDX-License-Identifier: EUPL-1.2

// Package cran serves R package repositories, laid out as CRAN is: install.packages reads src/contrib/PACKAGES,
// then downloads src/contrib/<package>_<version>.tar.gz.
//
// A hosted repository receives source packages by PUT at that path, each version once, and keeps the fields of
// its DESCRIPTION that PACKAGES lists as the asset's attributes: PACKAGES and PACKAGES.gz are computed from
// them when read. A proxy, of CRAN in the quick start, serves its remote's PACKAGES and caches the packages,
// binaries included, under the same paths; a group merges the PACKAGES of its repositories, the first one
// listing a version winning. PACKAGES.rds is never served, R then reading PACKAGES.gz; MD5sum, optional, is
// not listed for a hosted package.
package cran

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/format/dcf"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const contrib = "src/contrib/"

// indexFields are the fields of a DESCRIPTION that PACKAGES lists, in the order CRAN writes them.
var indexFields = []string{"Package", "Version", "Priority", "Depends", "Imports", "LinkingTo", "Suggests", "Enhances", "License", "License_is_FOSS", "License_restricts_use", "OS_type", "Archs", "NeedsCompilation"}

var (
	// sourceFile is <package>_<version>.tar.gz: a name of letters, digits and dots starting with a letter and
	// not ending with a dot, a version of at least two numbers parted by dots or dashes.
	sourceFile = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9.]*[A-Za-z0-9])_([0-9]+[.-][0-9]+(?:[.-][0-9]+)*)\.tar\.gz$`)
)

// Format is the R format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
)

func (Format) Name() string {
	return "r"
}

// MaxUpload is 100 MiB: CRAN asks for source packages under 10 MiB.
func (Format) MaxUpload() int64 {
	return 100 << 20
}

// Mutable is true for an index, in src/contrib/ or under bin/: a package version never changes.
func (Format) Mutable(
	p string,
) bool {
	base := p[strings.LastIndex(p, "/")+1:]
	return base == "PACKAGES" || base == "PACKAGES.gz" || base == "PACKAGES.rds"
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch p := strings.TrimPrefix(r.URL.Path, "/"); {
		case read && (p == contrib+"PACKAGES" || p == contrib+"PACKAGES.gz"):
			serveIndex(w, r, repo, svc, strings.HasSuffix(p, ".gz"))
		case read && p == contrib+"PACKAGES.rds":
			http.NotFound(w, r)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// upload stores a source package at its name, with the DESCRIPTION fields PACKAGES lists as attributes.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	name, found := strings.CutPrefix(p, contrib)
	parts := sourceFile.FindStringSubmatch(name)
	if !found || parts == nil {
		http.Error(w, "a source package goes to src/contrib/<package>_<version>.tar.gz", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, "source package", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	entry, err := readDescription(spooled, parts[1], parts[2])
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	// A map of strings always marshals.
	attributes, _ := json.Marshal(entry)
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/gzip",
		Component:   &meta.ComponentKey{Name: parts[1], Version: parts[2]},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "package already exists: "+name, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// readDescription reads the DESCRIPTION of a source package, which must name the package and version its file
// does, and keeps the fields PACKAGES lists.
func readDescription(
	gzipped io.Reader,
	name string,
	version string,
) (map[string]string, error) {
	raw, err := archive.TopFile(gzipped, "DESCRIPTION")
	if err != nil {
		return nil, err
	}
	paragraphs, err := dcf.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("the DESCRIPTION is not valid: %w", err)
	}
	if len(paragraphs) != 1 {
		return nil, fmt.Errorf("the DESCRIPTION has %d paragraphs, want 1", len(paragraphs))
	}
	d := paragraphs[0]
	if d.Get("Package") != name || d.Get("Version") != version {
		return nil, fmt.Errorf("the DESCRIPTION names %s %s, not %s %s", d.Get("Package"), d.Get("Version"), name, version)
	}
	entry := map[string]string{}
	for _, field := range indexFields {
		if v := d.Get(field); v != "" {
			entry[field] = v
		}
	}
	return entry, nil
}
