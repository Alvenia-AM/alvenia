// SPDX-License-Identifier: EUPL-1.2

package conan

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteList bounds a proxied list; ConanCenter's longest stay far under 1 MiB.
const maxRemoteList = 4 << 20

// listing is what a repository says of a list path: the revisions it holds, newest first, the files, or the
// binary packages of a recipe revision with what it knows of each.
type listing struct {
	revisions []revision
	files     []string
	packages  map[string]json.RawMessage
}

// serveList answers latest, revisions, files and search: from the first repository repo stands for that holds
// the path, revision lists merged.
func serveList(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
	k kind,
) {
	var found []listing
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		l, err := listingOf(r.Context(), svc, leaf, p, k)
		if err != nil {
			return err
		}
		found = append(found, l)
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if len(found) == 0 {
		http.NotFound(w, r)
		return
	}
	switch k {
	case files:
		listed := map[string]struct{}{}
		for _, f := range found[0].files {
			listed[f] = struct{}{}
		}
		core.WriteJSON(w, r, map[string]any{"files": listed})
	case search:
		packages := map[string]json.RawMessage{}
		for _, l := range found {
			for id, info := range l.packages {
				if _, seen := packages[id]; !seen {
					packages[id] = info
				}
			}
		}
		core.WriteJSON(w, r, packages)
	default:
		var merged []revision
		seen := map[string]bool{}
		for _, l := range found {
			for _, rev := range l.revisions {
				if !seen[rev.Revision] {
					seen[rev.Revision] = true
					merged = append(merged, rev)
				}
			}
		}
		if k == latest {
			core.WriteJSON(w, r, merged[0])
			return
		}
		core.WriteJSON(w, r, map[string]any{"revisions": merged})
	}
}

// listingOf reads what a hosted repository holds under the path, or what a proxy's remote lists there.
func listingOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	p string,
	k kind,
) (listing, error) {
	if leaf.Type == meta.Proxy {
		return remoteListing(ctx, svc, leaf, p, k)
	}
	// latest is the newest of the revisions beside it, search the packages of the revision.
	dir := p + "/"
	switch k {
	case latest:
		dir = strings.TrimSuffix(p, "latest") + "revisions/"
	case search:
		dir = strings.TrimSuffix(p, "search") + "packages/"
	}
	entries, err := svc.List(ctx, leaf, dir)
	if err != nil {
		return listing{}, err
	}
	l := listing{packages: map[string]json.RawMessage{}}
	for _, e := range entries {
		switch {
		case k == files && !e.Dir:
			l.files = append(l.files, e.Name)
		case k == search && e.Dir:
			// What a package was built for is in its conaninfo.txt, which conan reads once it downloads it.
			l.packages[e.Name] = json.RawMessage(`{}`)
		case e.Dir && (k == latest || k == revisions):
			l.revisions = append(l.revisions, revision{Revision: e.Name, Time: stamp(e.First)})
		}
	}
	if len(l.files) == 0 && len(l.revisions) == 0 && len(l.packages) == 0 {
		return listing{}, fmt.Errorf("%w: %s", core.ErrNotFound, p)
	}
	// The format writes times so that their order is the strings'.
	slices.SortStableFunc(l.revisions, func(a, b revision) int {
		return strings.Compare(b.Time, a.Time)
	})
	return l, nil
}

// remoteListing reads a list a proxy caches from its remote.
func remoteListing(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	p string,
	k kind,
) (listing, error) {
	c, err := svc.Get(ctx, leaf, p)
	if err != nil {
		return listing{}, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxRemoteList+1))
	if err != nil {
		return listing{}, fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, p, leaf.Name, err)
	}
	if len(raw) > maxRemoteList {
		return listing{}, fmt.Errorf("%w: %s of %s is larger than %d MiB", core.ErrRemote, p, leaf.Name, maxRemoteList>>20)
	}
	if k == search {
		var packages map[string]json.RawMessage
		if err := json.Unmarshal(raw, &packages); err != nil {
			return listing{}, fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, p, leaf.Name, err)
		}
		// As for a hosted repository, no package is no answer.
		if len(packages) == 0 {
			return listing{}, fmt.Errorf("%w: %s on remote of %s", core.ErrNotFound, p, leaf.Name)
		}
		return listing{packages: packages}, nil
	}
	var doc struct {
		revision
		Revisions []revision                 `json:"revisions"`
		Files     map[string]json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return listing{}, fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, p, leaf.Name, err)
	}
	l := listing{revisions: doc.Revisions}
	if doc.Revision != "" {
		l.revisions = []revision{doc.revision}
	}
	for f := range doc.Files {
		l.files = append(l.files, f)
	}
	slices.Sort(l.files)
	// A remote's list of nothing holds the path no more than a hosted repository without it.
	if (k == files && len(l.files) == 0) || (k != files && len(l.revisions) == 0) {
		return listing{}, fmt.Errorf("%w: %s on remote of %s", core.ErrNotFound, p, leaf.Name)
	}
	return l, nil
}
