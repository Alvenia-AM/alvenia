// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// distributionSuffixes are the files an index accepts: wheels and source distributions.
var distributionSuffixes = []string{".whl", ".tar.gz", ".zip"}

// missingFields answers an upload that lacks what names its file, or the file itself.
const missingFields = "name, version and content are required"

// maxFields bounds the fields sent before the file, a long description included: the same 10 MiB as the
// standard library's forms.
const maxFields = 10 << 20

// upload receives the legacy upload API that twine speaks: a multipart form whose fields come first and the file,
// in content, last. The form is read part by part, so the file goes to the blob store as it arrives, without a
// temporary copy; a file sent before the fields that name it is refused.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	form, err := r.MultipartReader()
	if err != nil {
		svc.BadBody(w, r, "upload form", err)
		return
	}
	fields := map[string]string{}
	left := int64(maxFields)
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			http.Error(w, missingFields, http.StatusBadRequest)
			return
		}
		if err != nil {
			svc.BadBody(w, r, "upload form", err)
			return
		}
		if part.FormName() == "content" {
			store(w, r, repo, svc, fields, part)
			return
		}
		value, err := io.ReadAll(io.LimitReader(part, left+1))
		if err != nil {
			svc.BadBody(w, r, "upload form", err)
			return
		}
		// Names count too: thousands of empty fields must not grow the map unchecked.
		if left -= int64(len(part.FormName()) + len(value)); left < 0 {
			http.Error(w, fmt.Sprintf("the fields of the upload form exceed %d MiB", maxFields>>20), http.StatusRequestEntityTooLarge)
			return
		}
		// A repeated field, such as a classifier, keeps its first value, as Request.FormValue did.
		if _, seen := fields[part.FormName()]; !seen {
			fields[part.FormName()] = string(value)
		}
	}
}

// store checks the fields read so far, then stores the file part as it is read, recorded only when it matches
// sha256_digest.
func store(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	fields map[string]string,
	file *multipart.Part,
) {
	if fields[":action"] != "file_upload" {
		http.Error(w, "unsupported action", http.StatusBadRequest)
		return
	}
	name, version, filename := fields["name"], fields["version"], file.FileName()
	if !validProject.MatchString(name) || version == "" || strings.ContainsAny(version, "/\\") {
		http.Error(w, missingFields, http.StatusBadRequest)
		return
	}
	project := normalize(name)
	p, err := core.CleanPath(packagesPrefix + project + "/" + version + "/" + filename)
	if err != nil || !hasDistributionSuffix(filename) || strings.Contains(filename, "/") {
		http.Error(w, "invalid distribution file name", http.StatusBadRequest)
		return
	}
	var content io.Reader = file
	var metadata []byte
	// A wheel is read twice, for the core metadata it holds, then to be stored: it is spooled first.
	if strings.HasSuffix(filename, ".whl") {
		spooled, err := core.Spool(file)
		if err != nil {
			svc.BadBody(w, r, "upload form", err)
			return
		}
		defer func() {
			_ = spooled.Close()
		}()
		if metadata, err = wheelMetadata(spooled, spooled.Size); err != nil {
			http.Error(w, "invalid wheel: "+err.Error(), http.StatusBadRequest)
			return
		}
		content = spooled
	}
	var attributes json.RawMessage
	if requires := fields["requires_python"]; requires != "" {
		if attributes, err = json.Marshal(map[string]string{"requires_python": requires}); err != nil {
			svc.WriteError(w, r, err)
			return
		}
	}
	component := &meta.ComponentKey{Name: project, Version: version}
	// New refuses an existing file before it is read, and once more as it is recorded.
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/octet-stream",
		Component:   component,
		Attributes:  attributes,
		New:         true,
		Digest:      blob.Digest(strings.ToLower(fields["sha256_digest"])),
	}, content)
	if errors.Is(err, core.ErrExists) {
		http.Error(w, "file already exists: "+filename, http.StatusBadRequest)
		return
	}
	if errors.Is(err, core.ErrDigestMismatch) {
		http.Error(w, "content does not match sha256_digest", http.StatusBadRequest)
		return
	}
	// A form cut short while the file streams in is the client's, as the form's other faults are.
	if errors.Is(err, io.ErrUnexpectedEOF) {
		svc.BadBody(w, r, "upload form", err)
		return
	}
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if metadata != nil {
		meta := core.Upload{Path: p + metadataSuffix, ContentType: "text/plain; charset=utf-8", Component: component}
		if _, err := svc.Store(r.Context(), repo, meta, bytes.NewReader(metadata)); err != nil {
			svc.WriteError(w, r, err)
			return
		}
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

// wheelMetadata reads the core metadata of a wheel, the METADATA of its one <name>-<version>.dist-info folder.
func wheelMetadata(
	wheel io.ReaderAt,
	size int64,
) ([]byte, error) {
	return archive.ZipFile(wheel, size, "METADATA", func(entry string) bool {
		folder, name, ok := strings.Cut(entry, "/")
		return ok && name == "METADATA" && strings.HasSuffix(folder, ".dist-info")
	})
}
