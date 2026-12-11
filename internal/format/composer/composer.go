// SPDX-License-Identifier: EUPL-1.2

// Package composer serves PHP package repositories for Composer 2: it reads packages.json, whose metadata-url
// leads to p2/<vendor>/<name>.json for tagged versions and p2/<vendor>/<name>~dev.json for dev ones.
//
// A hosted repository receives a version as a zip by PUT at packages/<vendor>/<name>/<version>.zip, once, and
// keeps its composer.json as the asset's attributes, from which the p2 files are computed, each version's dist
// linking the zip. A proxy, of Packagist in the quick start, serves its remote's p2 files as they are; their
// dists stay on the remote's hosts, such as GitHub. A group merges the p2 files of its repositories, expanding
// Packagist's minified ones, the first listing a version winning.
package composer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	metadataDir = "p2/"
	distDir     = "packages/"
)

var (
	// validPackage is Composer's rule for vendor/name: lowercase, separated by dots, dashes or underscores.
	validPackage = regexp.MustCompile(`^[a-z0-9]([_.-]?[a-z0-9]+)*/[a-z0-9](([_.]|-{1,2})?[a-z0-9]+)*$`)
	// validVersion accepts a version as a tag or a branch names it, without a slash.
	validVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
)

// Format is the Composer format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
)

func (Format) Name() string {
	return "composer"
}

// MaxUpload is 500 MiB, Packagist's limit for a dist.
func (Format) MaxUpload() int64 {
	return 500 << 20
}

// Mutable is true for packages.json and the p2 files: a version's zip never changes.
func (Format) Mutable(
	p string,
) bool {
	return p == "packages.json" || strings.HasPrefix(p, metadataDir)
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
		case read && p == "packages.json":
			servePackagesJSON(w, r, repo)
		// A proxy passes its remote's metadata on as it is.
		case read && strings.HasPrefix(p, metadataDir) && repo.Type != meta.Proxy:
			serveMetadata(w, r, repo, svc, strings.TrimPrefix(p, metadataDir))
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// servePackagesJSON answers the repository's root: where to find each package's metadata.
func servePackagesJSON(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"packages":     []any{},
		"metadata-url": core.Address(repo.Organization, repo.Name) + metadataDir + "%package%.json",
	})
}

// upload stores a version's zip at packages/<vendor>/<name>/<version>.zip, with its composer.json as attributes.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	rest, ok := strings.CutPrefix(p, distDir)
	name := path.Dir(rest)
	version, isZip := strings.CutSuffix(path.Base(rest), ".zip")
	if !ok || !isZip || !validPackage.MatchString(name) || !validVersion.MatchString(version) {
		http.Error(w, "a version goes to packages/<vendor>/<name>/<version>.zip", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, "zip", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	// Read at its offsets, the zip leaves the file where Store starts.
	manifest, err := readManifest(spooled, spooled.Size, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	manifest["version"] = version
	// Where to fetch the version is the repository's to say, from the zip it holds.
	delete(manifest, "dist")
	delete(manifest, "source")
	// A manifest read as JSON writes back as JSON: a failure here is the server's.
	attributes, err := json.Marshal(manifest)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/zip",
		Component:   &meta.ComponentKey{Name: name, Version: version},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "version already exists: "+name+" "+version, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// readManifest reads the composer.json of a zip, at its root, else in a top folder as a GitHub zipball has it,
// which must name the package. Numbers are kept as written.
func readManifest(
	zipped io.ReaderAt,
	size int64,
	name string,
) (map[string]any, error) {
	raw, err := archive.ZipFile(zipped, size, "composer.json", func(entry string) bool {
		return entry == "composer.json"
	})
	// Only a zip without one at its root is looked into: a root manifest unreadable is the answer.
	if errors.Is(err, archive.ErrMissing) {
		raw, err = archive.ZipFile(zipped, size, "composer.json", func(entry string) bool {
			_, rest, nested := strings.Cut(entry, "/")
			return nested && rest == "composer.json"
		})
	}
	if err != nil {
		return nil, err
	}
	var manifest map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("the composer.json is not a JSON object: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the composer.json holds more than one JSON value")
	}
	if manifest == nil {
		return nil, errors.New("the composer.json is not a JSON object: null")
	}
	if manifest["name"] != name {
		return nil, fmt.Errorf("the composer.json names %v, not %s", manifest["name"], name)
	}
	return manifest, nil
}
