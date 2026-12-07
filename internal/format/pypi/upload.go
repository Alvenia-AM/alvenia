// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// distributionSuffixes are the files an index accepts: wheels and source distributions.
var distributionSuffixes = []string{".whl", ".tar.gz", ".zip"}

// maxMemory keeps small uploads in memory; larger ones spill to temporary files.
const maxMemory = 32 << 20

// upload receives the legacy upload API that twine speaks: a multipart form with the file in content.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	if err := r.ParseMultipartForm(maxMemory); err != nil {
		http.Error(w, "invalid upload form: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer func() {
		_ = r.MultipartForm.RemoveAll()
	}()
	if r.FormValue(":action") != "file_upload" {
		http.Error(w, "unsupported action", http.StatusBadRequest)
		return
	}
	name, version := r.FormValue("name"), r.FormValue("version")
	file, header, err := r.FormFile("content")
	if err != nil || !validProject.MatchString(name) || version == "" || strings.ContainsAny(version, "/\\") {
		http.Error(w, "name, version and content are required", http.StatusBadRequest)
		return
	}
	defer func() {
		_ = file.Close()
	}()
	project := normalize(name)
	p, err := core.CleanPath(packagesPrefix + project + "/" + version + "/" + header.Filename)
	if err != nil || !hasDistributionSuffix(header.Filename) || strings.Contains(header.Filename, "/") {
		http.Error(w, "invalid distribution file name", http.StatusBadRequest)
		return
	}
	if exists, err := svc.Exists(r.Context(), repo, p); err != nil || exists {
		if err == nil {
			http.Error(w, "file already exists: "+header.Filename, http.StatusBadRequest)
			return
		}
		svc.WriteError(w, r, err)
		return
	}
	if want := r.FormValue("sha256_digest"); want != "" {
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil {
			svc.WriteError(w, r, err)
			return
		}
		if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(want) {
			http.Error(w, "content does not match sha256_digest", http.StatusBadRequest)
			return
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			svc.WriteError(w, r, err)
			return
		}
	}
	component := &meta.ComponentKey{Name: project, Version: version}
	if _, err := svc.Put(r.Context(), repo, p, "application/octet-stream", component, file); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if err := writePage(r.Context(), repo, svc, project); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func hasDistributionSuffix(
	file string,
) bool {
	for _, s := range distributionSuffixes {
		if strings.HasSuffix(file, s) {
			return true
		}
	}
	return false
}
