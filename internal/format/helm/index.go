// SPDX-License-Identifier: EUPL-1.2

package helm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteIndex bounds a proxied index.yaml; the largest public ones stay well under it.
const maxRemoteIndex = 64 << 20

// index is the index.yaml of a chart repository: each chart's versions, as Helm reads them.
type index struct {
	APIVersion string                      `yaml:"apiVersion"`
	Entries    map[string][]map[string]any `yaml:"entries"`
	Generated  time.Time                   `yaml:"generated"`
}

// merged gathers the versions of several indexes, the first one listing a version winning.
type merged struct {
	index
	seen map[string]bool
}

func newMerged() *merged {
	return &merged{index: index{APIVersion: "v1", Entries: map[string][]map[string]any{}}, seen: map[string]bool{}}
}

func (m *merged) add(
	name string,
	entry map[string]any,
) {
	version, _ := entry["version"].(string)
	key := name + "\x00" + version
	if m.seen[key] {
		return
	}
	m.seen[key] = true
	m.Entries[name] = append(m.Entries[name], entry)
}

// serveIndex answers index.yaml: the charts of a hosted repository, its remote's index for a proxy, the merge of
// both for a group.
func serveIndex(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	m := newMerged()
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		return addLeaf(r.Context(), svc, leaf, m)
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	m.Generated = time.Now().UTC()
	out, err := yaml.Marshal(m.index)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(out)
}

func addLeaf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	m *merged,
) error {
	if leaf.Type == meta.Proxy {
		return addRemote(ctx, svc, leaf, m)
	}
	// Only charts carry attributes: their Chart.yaml.
	charts, err := svc.IndexedUnder(ctx, leaf, "")
	if err != nil {
		return err
	}
	for _, a := range charts {
		var entry map[string]any
		if err := json.Unmarshal(a.Attributes, &entry); err != nil {
			return fmt.Errorf("chart %s in %s: %w", a.Path, leaf.Name, err)
		}
		name, _ := entry["name"].(string)
		if name == "" {
			return fmt.Errorf("chart %s in %s: its attributes name no chart", a.Path, leaf.Name)
		}
		entry["urls"] = []string{a.Path}
		entry["digest"] = string(a.Digest)
		entry["created"] = a.CreatedAt.UTC()
		m.add(name, entry)
	}
	return nil
}

// addRemote adds the cached index of a proxy, its links under the remote made relative to the proxy.
func addRemote(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	m *merged,
) error {
	c, err := svc.Get(ctx, proxy, indexPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxRemoteIndex+1))
	if err != nil {
		return fmt.Errorf("read the index of %s: %w", proxy.Name, err)
	}
	if len(raw) > maxRemoteIndex {
		return fmt.Errorf("%w: the index of %s is larger than %d MiB", core.ErrRemote, proxy.Name, maxRemoteIndex>>20)
	}
	var remote index
	if err := yaml.Unmarshal(raw, &remote); err != nil {
		return fmt.Errorf("%w: the index of %s: %w", core.ErrRemote, proxy.Name, err)
	}
	base := strings.TrimSuffix(proxy.RemoteURL, "/") + "/"
	// In name order, so the same remote index always gives the same merge.
	for _, name := range slices.Sorted(maps.Keys(remote.Entries)) {
		for _, entry := range remote.Entries[name] {
			// An empty entry of a third-party index is skipped, not written into.
			if entry == nil {
				continue
			}
			if urls, ok := entry["urls"]; ok {
				entry["urls"] = localURLs(urls, base)
			}
			m.add(name, entry)
		}
	}
	return nil
}

// localURLs makes each link under base relative, so the proxy serves and caches it; a link elsewhere stays.
func localURLs(
	urls any,
	base string,
) any {
	list, ok := urls.([]any)
	if !ok {
		return urls
	}
	out := make([]any, len(list))
	for i, u := range list {
		s, isString := u.(string)
		if rest, under := strings.CutPrefix(s, base); isString && under && rest != "" {
			out[i] = rest
			continue
		}
		out[i] = u
	}
	return out
}
