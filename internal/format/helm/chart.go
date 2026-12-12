// SPDX-License-Identifier: EUPL-1.2

package helm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"

	"go.yaml.in/yaml/v4"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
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

// readChart reads the Chart.yaml at the top folder of a chart archive.
func readChart(
	gzipped io.Reader,
) (chart, error) {
	raw, err := archive.TopFile(gzipped, "Chart.yaml")
	if err != nil {
		return chart{}, err
	}
	return parseChart(raw)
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
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, "chart archive", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	c, err := readChart(spooled)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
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
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "chart already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}
