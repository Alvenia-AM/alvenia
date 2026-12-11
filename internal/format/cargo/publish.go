// SPDX-License-Identifier: EUPL-1.2

package cargo

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxMetadata bounds the JSON cargo publish sends before the crate.
const maxMetadata = 1 << 20

// publishedDep is a dependency as cargo publish describes it.
type publishedDep struct {
	Name               string   `json:"name"`
	VersionReq         string   `json:"version_req"`
	Features           []string `json:"features"`
	Optional           bool     `json:"optional"`
	DefaultFeatures    bool     `json:"default_features"`
	Target             *string  `json:"target"`
	Kind               string   `json:"kind"`
	Registry           *string  `json:"registry"`
	ExplicitNameInToml *string  `json:"explicit_name_in_toml"`
}

// published is what cargo publish says of a version.
type published struct {
	Name        string              `json:"name"`
	Vers        string              `json:"vers"`
	Deps        []publishedDep      `json:"deps"`
	Features    map[string][]string `json:"features"`
	Links       *string             `json:"links"`
	RustVersion *string             `json:"rust_version"`
}

// indexDep is a dependency as an index line lists it: named as the crate's code names it, package naming the
// crate it renames.
type indexDep struct {
	Name            string   `json:"name"`
	Req             string   `json:"req"`
	Features        []string `json:"features"`
	Optional        bool     `json:"optional"`
	DefaultFeatures bool     `json:"default_features"`
	Target          *string  `json:"target"`
	Kind            string   `json:"kind"`
	Registry        *string  `json:"registry,omitempty"`
	Package         *string  `json:"package,omitempty"`
}

// indexLine is one version of a crate in its index file.
type indexLine struct {
	Name        string              `json:"name"`
	Vers        string              `json:"vers"`
	Deps        []indexDep          `json:"deps"`
	Cksum       string              `json:"cksum"`
	Features    map[string][]string `json:"features"`
	Yanked      bool                `json:"yanked"`
	Links       *string             `json:"links"`
	V           int                 `json:"v"`
	RustVersion *string             `json:"rust_version,omitempty"`
}

// line turns what cargo published into the index line of the crate whose SHA-256 is cksum.
func (p published) line(
	cksum string,
) indexLine {
	deps := make([]indexDep, 0, len(p.Deps))
	for _, d := range p.Deps {
		// As for the crate's own features, cargo reads a list.
		if d.Features == nil {
			d.Features = []string{}
		}
		dep := indexDep{
			Name:            d.Name,
			Req:             d.VersionReq,
			Features:        d.Features,
			Optional:        d.Optional,
			DefaultFeatures: d.DefaultFeatures,
			Target:          d.Target,
			Kind:            d.Kind,
			Registry:        d.Registry,
		}
		if d.ExplicitNameInToml != nil {
			pkg := d.Name
			dep.Name, dep.Package = *d.ExplicitNameInToml, &pkg
		}
		deps = append(deps, dep)
	}
	// Cargo reads features as a map: null would fail its whole index file.
	if p.Features == nil {
		p.Features = map[string][]string{}
	}
	// Version 2 of the index line allows the dep: and ?/ feature syntax, which older cargos would choke on.
	v := 1
	for _, values := range p.Features {
		for _, f := range values {
			if strings.HasPrefix(f, "dep:") || strings.Contains(f, "?/") {
				v = 2
			}
		}
	}
	return indexLine{
		Name:        p.Name,
		Vers:        p.Vers,
		Deps:        deps,
		Cksum:       cksum,
		Features:    p.Features,
		Links:       p.Links,
		V:           v,
		RustVersion: p.RustVersion,
	}
}

// publishCrate receives cargo publish: a little-endian 32-bit length and the JSON metadata, then a length and
// the .crate.
func publishCrate(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	var p published
	if err := readMetadata(r.Body, &p); err != nil {
		cargoError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validName.MatchString(p.Name) || !validVersion.MatchString(p.Vers) {
		cargoError(w, http.StatusBadRequest, "invalid crate name or version: "+p.Name+" "+p.Vers)
		return
	}
	var size uint32
	if err := binary.Read(r.Body, binary.LittleEndian, &size); err != nil {
		cargoError(w, http.StatusBadRequest, "no crate after the metadata")
		return
	}
	spooled, err := core.Spool(io.LimitReader(r.Body, int64(size)))
	if err != nil {
		svc.BadBody(w, r, "crate", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	if spooled.Size != int64(size) {
		cargoError(w, http.StatusBadRequest, "the crate is shorter than announced")
		return
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, spooled); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	attributes, err := json.Marshal(p.line(hex.EncodeToString(sum.Sum(nil))))
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        downloadPath(p.Name, p.Vers),
		ContentType: "application/x-tar",
		Component:   &meta.ComponentKey{Name: p.Name, Version: p.Vers},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		cargoError(w, http.StatusBadRequest, "crate version "+p.Name+" "+p.Vers+" already exists")
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"warnings":{"invalid_categories":[],"invalid_badges":[],"other":[]}}`)
	}
}

// readMetadata reads the length-prefixed JSON that starts a publish.
func readMetadata(
	r io.Reader,
	p *published,
) error {
	var size uint32
	if err := binary.Read(r, binary.LittleEndian, &size); err != nil {
		return errors.New("no metadata length")
	}
	if size > maxMetadata {
		return fmt.Errorf("the metadata is larger than %d MiB", maxMetadata>>20)
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(r, raw); err != nil {
		return errors.New("the metadata is shorter than announced")
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return fmt.Errorf("invalid metadata: %w", err)
	}
	return nil
}

// cargoError answers as cargo shows a refusal: {"errors": [{"detail": ...}]}.
func cargoError(
	w http.ResponseWriter,
	status int,
	detail string,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"detail": detail}}})
}
