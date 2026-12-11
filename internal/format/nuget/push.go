// SPDX-License-Identifier: EUPL-1.2

package nuget

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// attributes is what a .nupkg keeps in its record: the version its package's list shows and its .nuspec, kept
// with it so a version is stored whole or not at all.
type attributes struct {
	Version string `json:"version"`
	Nuspec  string `json:"nuspec"`
}

// push receives dotnet nuget push: a multipart form whose first file part is the .nupkg.
func push(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	form, err := r.MultipartReader()
	if err != nil {
		svc.BadBody(w, r, "push form", err)
		return
	}
	part, err := form.NextPart()
	if err != nil {
		svc.BadBody(w, r, "push form", err)
		return
	}
	defer func() {
		_ = part.Close()
	}()
	spooled, err := core.Spool(part)
	if err != nil {
		svc.BadBody(w, r, "package", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	nuspec, id, version, err := readNuspec(spooled, spooled.Size)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A struct of strings always marshals.
	attrs, _ := json.Marshal(attributes{Version: version, Nuspec: string(nuspec)})
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        nupkgPath(id, version),
		ContentType: "application/octet-stream",
		Component:   &meta.ComponentKey{Name: id, Version: version},
		Attributes:  attrs,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		// NuGet's answer to a version pushed twice.
		http.Error(w, "package "+id+" "+version+" already exists", http.StatusConflict)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// rootOf reads a .nuspec up to its root element, refusing a DTD as NuGet does (DtdProcessing.Prohibit in
// NuGet.Client's XmlUtility): the format has a schema and no DTD. encoding/xml would expand none of its
// entities, and ZipFile bounds what is read.
func rootOf(
	nuspec []byte,
) (xml.StartElement, *xml.Decoder, error) {
	dec := xml.NewDecoder(bytes.NewReader(nuspec))
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, nil, fmt.Errorf("the .nuspec is not valid XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			if bytes.HasPrefix(bytes.TrimSpace(t), []byte("DOCTYPE")) {
				return xml.StartElement{}, nil, errors.New("the .nuspec declares a DTD, which NuGet refuses")
			}
		case xml.StartElement:
			return t, dec, nil
		}
	}
}

// readNuspec reads the .nuspec at the root of a .nupkg, and the id and normalized version it declares.
func readNuspec(
	nupkg io.ReaderAt,
	size int64,
) ([]byte, string, string, error) {
	raw, err := archive.ZipFile(nupkg, size, ".nuspec", func(entry string) bool {
		return !strings.Contains(entry, "/") && strings.HasSuffix(strings.ToLower(entry), ".nuspec")
	})
	if err != nil {
		return nil, "", "", err
	}
	root, dec, err := rootOf(raw)
	if err != nil {
		return nil, "", "", err
	}
	var spec struct {
		Metadata struct {
			ID      string `xml:"id"`
			Version string `xml:"version"`
		} `xml:"metadata"`
	}
	if err := dec.DecodeElement(&spec, &root); err != nil {
		return nil, "", "", fmt.Errorf("the .nuspec is not valid XML: %w", err)
	}
	id := spec.Metadata.ID
	if !validID(id) {
		return nil, "", "", fmt.Errorf("invalid package id %q in the .nuspec", id)
	}
	version, ok := normalize(spec.Metadata.Version)
	if !ok {
		return nil, "", "", fmt.Errorf("invalid version %q in the .nuspec", spec.Metadata.Version)
	}
	return raw, id, version, nil
}
