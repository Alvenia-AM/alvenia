// SPDX-License-Identifier: EUPL-1.2

package composer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteMetadata bounds a proxied p2 file; the largest packages' stay under a few MiB.
const maxRemoteMetadata = 32 << 20

// metadata is a p2 file: the versions of one package, minified or not.
type metadata struct {
	Minified string                                  `json:"minified,omitempty"`
	Packages map[string][]map[string]json.RawMessage `json:"packages"`
}

// serveMetadata answers p2/<vendor>/<name>.json, or <name>~dev.json for dev versions: the versions of the
// package in each repository repo stands for, expanded, the first listing a version winning.
func serveMetadata(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	file string,
) {
	stem, ok := strings.CutSuffix(file, ".json")
	name, dev := strings.CutSuffix(stem, "~dev")
	if !ok || !validPackage.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	// A hosted zip is linked through the repository asked, a group serving its members' files; a proxied
	// version keeps the dist its remote gives.
	link := core.BaseURL(r) + core.Address(repo.Organization, repo.Name)
	var versions []map[string]json.RawMessage
	seen := map[string]bool{}
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := versionsOf(r.Context(), svc, leaf, name, file, dev, link)
		if err != nil {
			return err
		}
		for _, v := range found {
			// Composer can do nothing with an entry of no version.
			if version := versionOf(v); version != "" && !seen[version] {
				seen[version] = true
				versions = append(versions, v)
			}
		}
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	// A package no repository knows is a 404, as Composer expects.
	if len(versions) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(metadata{Packages: map[string][]map[string]json.RawMessage{name: versions}})
}

// versionsOf reads the versions of a package that a hosted repository holds, dev ones or tagged ones, or that
// a proxy's p2 file lists, expanded.
func versionsOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	name string,
	file string,
	dev bool,
	link string,
) ([]map[string]json.RawMessage, error) {
	if leaf.Type == meta.Proxy {
		return remoteVersions(ctx, svc, leaf, name, file)
	}
	zips, err := svc.IndexedUnder(ctx, leaf, distDir+name+"/")
	if err != nil {
		return nil, err
	}
	var versions []map[string]json.RawMessage
	for _, a := range zips {
		var v map[string]json.RawMessage
		if err := json.Unmarshal(a.Attributes, &v); err != nil {
			return nil, fmt.Errorf("version %s in %s: %w", a.Path, leaf.Name, err)
		}
		if v == nil {
			return nil, fmt.Errorf("version %s in %s: its attributes are null", a.Path, leaf.Name)
		}
		if isDev(versionOf(v)) != dev {
			continue
		}
		// A map of strings always marshals.
		dist, _ := json.Marshal(map[string]string{"type": "zip", "url": link + a.Path})
		v["dist"] = dist
		versions = append(versions, v)
	}
	return versions, nil
}

// versionOf is the version an entry names, empty when it names none.
func versionOf(
	v map[string]json.RawMessage,
) string {
	var version string
	_ = json.Unmarshal(v["version"], &version)
	return version
}

// isDev reports whether Composer files version under ~dev.json: a branch, dev-<name> or <version>-dev.
func isDev(
	version string,
) bool {
	return strings.HasPrefix(version, "dev-") || strings.HasSuffix(version, "-dev")
}

// remoteVersions reads a proxy's cached p2 file, expanding it when minified.
func remoteVersions(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	name string,
	file string,
) ([]map[string]json.RawMessage, error) {
	c, err := svc.Get(ctx, proxy, metadataDir+file)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxRemoteMetadata+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxRemoteMetadata {
		return nil, fmt.Errorf("%w: %s of %s is larger than %d MiB", core.ErrRemote, file, proxy.Name, maxRemoteMetadata>>20)
	}
	var m metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, file, proxy.Name, err)
	}
	versions := m.Packages[name]
	if m.Minified != "" {
		versions = expand(versions)
	}
	return versions, nil
}

// expand undoes Composer's minifying: each version holds only what changed since the one before it, a key
// set to "__unset" being removed.
func expand(
	minified []map[string]json.RawMessage,
) []map[string]json.RawMessage {
	out := make([]map[string]json.RawMessage, 0, len(minified))
	current := map[string]json.RawMessage{}
	for _, changes := range minified {
		next := make(map[string]json.RawMessage, len(current)+len(changes))
		for k, v := range current {
			next[k] = v
		}
		for k, v := range changes {
			if string(v) == `"__unset"` {
				delete(next, k)
				continue
			}
			next[k] = v
		}
		out = append(out, next)
		current = next
	}
	return out
}
