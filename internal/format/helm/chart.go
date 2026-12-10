// SPDX-License-Identifier: EUPL-1.2

package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// maxChartYAML bounds the Chart.yaml read from an archive.
	maxChartYAML = 1 << 20
	// maxUnpacked bounds what is decompressed while looking for the Chart.yaml: helm package writes it first,
	// so a larger read is an archive built to burn CPU.
	maxUnpacked = 64 << 20
)

var (
	// validName accepts the chart names Helm accepts: lowercase letters, digits, dots, dashes and underscores,
	// alphanumeric at both ends.
	validName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)
	// validVersion accepts a semantic version, with Helm's optional leading v.
	validVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// chart is what an index needs of an uploaded archive: its name, its version and its whole Chart.yaml.
type chart struct {
	name     string
	version  string
	metadata map[string]any
}

// file is where a hosted repository keeps the chart, the name helm package gives it.
func (c chart) file() string {
	return c.name + "-" + c.version + ".tgz"
}

// readChart reads the Chart.yaml at the top folder of a gzipped tar archive.
func readChart(
	archive []byte,
) (chart, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return chart{}, fmt.Errorf("not a gzipped archive: %w", err)
	}
	tr := tar.NewReader(io.LimitReader(gz, maxUnpacked))
	for {
		h, err := tr.Next()
		// The limit cuts the archive anywhere, an entry's middle included.
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return chart{}, fmt.Errorf("no Chart.yaml at the top folder of the archive's first %d MiB", maxUnpacked>>20)
		}
		if err != nil {
			return chart{}, fmt.Errorf("read archive: %w", err)
		}
		top, rest, _ := strings.Cut(h.Name, "/")
		if top == "" || rest != "Chart.yaml" || h.Typeflag != tar.TypeReg {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(tr, maxChartYAML+1))
		if err != nil {
			return chart{}, fmt.Errorf("read Chart.yaml: %w", err)
		}
		if len(raw) > maxChartYAML {
			return chart{}, fmt.Errorf("the Chart.yaml is larger than %d MiB", maxChartYAML>>20)
		}
		return parseChart(raw)
	}
}

func parseChart(
	raw []byte,
) (chart, error) {
	var metadata map[string]any
	if err := yaml.Unmarshal(raw, &metadata); err != nil {
		return chart{}, fmt.Errorf("read the Chart.yaml: %w", err)
	}
	name, _ := metadata["name"].(string)
	version, _ := metadata["version"].(string)
	if !validName.MatchString(name) {
		return chart{}, fmt.Errorf("invalid chart name %q", name)
	}
	if !validVersion.MatchString(version) {
		return chart{}, fmt.Errorf("invalid chart version %q", version)
	}
	return chart{name: name, version: version, metadata: metadata}, nil
}

// upload stores a chart archive at the name helm package gives it, with its Chart.yaml as attributes.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	archive, err := io.ReadAll(r.Body)
	if err != nil {
		svc.BadBody(w, r, "chart archive", err)
		return
	}
	c, err := readChart(archive)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if p != c.file() {
		http.Error(w, "the chart "+c.name+" "+c.version+" goes to "+c.file(), http.StatusBadRequest)
		return
	}
	attributes, err := json.Marshal(c.metadata)
	if err != nil {
		http.Error(w, "Chart.yaml: "+err.Error(), http.StatusBadRequest)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/gzip",
		Component:   &meta.ComponentKey{Name: c.name, Version: c.version},
		Attributes:  attributes,
		New:         true,
	}, bytes.NewReader(archive))
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "chart already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}
