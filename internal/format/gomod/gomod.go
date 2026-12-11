// SPDX-License-Identifier: EUPL-1.2

// Package gomod serves the module proxy protocol the go command reads when GOPROXY names a repository.
//
// A module version is three files under <module>/@v/: <version>.info (its JSON), <version>.mod (its go.mod)
// and <version>.zip (its source), the module path and version case-escaped as the protocol requires. A proxy
// caches them from its remote, proxy.golang.org by default; its <module>/@v/list and <module>/@latest are
// revalidated after the repository's metadata max age. A hosted repository receives the three files by PUT,
// each once: the go command has no publish verb, so they are the files go mod download leaves in its cache,
// or the ones a module zip tool writes. Its list is computed from the versions whose three files it holds. A group
// serves a file from its first repository holding it, and the union of its repositories' lists.
//
// The go command checks every module against the checksum database: a private module needs GONOSUMDB.
package gomod

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	modzip "golang.org/x/mod/zip"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	versionsDir = "/@v/"
	listSuffix  = "/@v/list"
	latest      = "/@latest"
	// maxMeta bounds a .info, a few dozen bytes of JSON, and a .mod, a go.mod.
	maxMeta = 1 << 20
	// maxList bounds what is read of a remote's list: thousands of versions take well under it.
	maxList = 4 << 20
)

// contentTypes are the types of a version's files, by extension; parseVersionFile accepts no other.
var contentTypes = map[string]string{
	"info": "application/json",
	"mod":  "text/plain; charset=utf-8",
	"zip":  "application/zip",
}

// Format is the Go module format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
)

func (Format) Name() string {
	return "go"
}

// MaxUpload is the 500 MiB the go command accepts for a module zip.
func (Format) MaxUpload() int64 {
	return 500 << 20
}

// Mutable is true for what a new version changes, the list and @latest; a version's files never change.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasSuffix(p, listSuffix) || strings.HasSuffix(p, latest)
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
		if strings.HasSuffix(p, listSuffix) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			serveList(w, r, repo, svc, strings.TrimSuffix(p, listSuffix))
			return
		}
		files.ServeHTTP(w, r)
	})
}

// versionFile is a file of a module version, its path, version and kind unescaped from the request path.
type versionFile struct {
	module  string
	version string
	ext     string
}

// parseVersionFile reads <escaped module>/@v/<escaped version>.<info|mod|zip>.
func parseVersionFile(
	p string,
) (versionFile, bool) {
	escapedModule, file, ok := strings.Cut(p, versionsDir)
	if !ok {
		return versionFile{}, false
	}
	dot := strings.LastIndex(file, ".")
	if dot < 0 {
		return versionFile{}, false
	}
	ext := file[dot+1:]
	if _, ok := contentTypes[ext]; !ok {
		return versionFile{}, false
	}
	mod, err := module.UnescapePath(escapedModule)
	if err != nil {
		return versionFile{}, false
	}
	version, err := module.UnescapeVersion(file[:dot])
	if err != nil || module.Check(mod, version) != nil || !canonical(version) {
		return versionFile{}, false
	}
	return versionFile{module: mod, version: version, ext: ext}, true
}

// canonical reports whether v is a version in its one written form, the +incompatible of a v2+ module without
// go.mod allowed, as semver.Canonical drops build metadata.
func canonical(
	v string,
) bool {
	base := strings.TrimSuffix(v, "+incompatible")
	return semver.IsValid(base) && semver.Canonical(base) == base
}

// upload stores one file of a module version in a hosted repository; a .info must name its own version.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	f, ok := parseVersionFile(p)
	if !ok {
		http.Error(w, "not a module version file: <module>/@v/<version>.info, .mod or .zip", http.StatusBadRequest)
		return
	}
	body := r.Body
	// A .info and a .mod are small and read whole, to check they belong to the version they are sent as.
	if f.ext == "info" || f.ext == "mod" {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxMeta+1))
		if err != nil {
			svc.BadBody(w, r, "version file", err)
			return
		}
		if len(raw) > maxMeta {
			http.Error(w, fmt.Sprintf("a .%s is at most %d MiB", f.ext, maxMeta>>20), http.StatusRequestEntityTooLarge)
			return
		}
		var info struct{ Version string }
		switch {
		case f.ext == "info" && (json.Unmarshal(raw, &info) != nil || info.Version != f.version):
			http.Error(w, "the .info must be JSON naming version "+f.version, http.StatusBadRequest)
			return
		case f.ext == "mod" && modfile.ModulePath(raw) != f.module:
			http.Error(w, "the .mod must declare module "+f.module, http.StatusBadRequest)
			return
		}
		body = io.NopCloser(bytes.NewReader(raw))
	}
	// A version's files are stored once: a zip that is not this module's would block the version for good.
	if f.ext == "zip" {
		spooled, err := core.Spool(r.Body)
		if err != nil {
			svc.BadBody(w, r, "module zip", err)
			return
		}
		defer func() {
			_ = spooled.Close()
		}()
		checked, err := modzip.CheckZip(module.Version{Path: f.module, Version: f.version}, spooled.Name())
		if err == nil {
			err = checked.Err()
		}
		if err != nil {
			http.Error(w, "the .zip is not a module zip of "+f.module+"@"+f.version+": "+err.Error(), http.StatusBadRequest)
			return
		}
		body = spooled
	}
	_, err := svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: contentTypes[f.ext],
		Component:   &meta.ComponentKey{Name: f.module, Version: f.version},
		New:         true,
	}, body)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "module file already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}
