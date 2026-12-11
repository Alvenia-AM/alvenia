// SPDX-License-Identifier: EUPL-1.2

package gomod

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// serveList answers <module>/@v/list: the released versions of the module in each repository repo stands for,
// once each and in semantic order. Pseudo-versions are left out, as proxy.golang.org leaves them.
func serveList(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	escapedModule string,
) {
	if _, err := module.UnescapePath(escapedModule); err != nil {
		http.NotFound(w, r)
		return
	}
	var versions []string
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := versionsOf(r.Context(), svc, leaf, escapedModule)
		versions = append(versions, found...)
		return err
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	versions = slices.DeleteFunc(versions, func(v string) bool {
		return !canonical(v) || module.IsPseudoVersion(v)
	})
	semver.Sort(versions)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	for _, v := range slices.Compact(versions) {
		_, _ = io.WriteString(w, v+"\n")
	}
}

// versionsOf reads the versions a hosted repository holds the .info of, or the lines of a proxy's list.
func versionsOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	escapedModule string,
) ([]string, error) {
	var versions []string
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(ctx, leaf, escapedModule+listSuffix)
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		raw, err := io.ReadAll(io.LimitReader(c.Body, maxList+1))
		if err != nil {
			return nil, err
		}
		// Refused rather than cut: a version cut short may still read as another, valid one.
		if len(raw) > maxList {
			return nil, fmt.Errorf("%w: the list of %s is larger than %d MiB", core.ErrRemote, escapedModule, maxList>>20)
		}
		for line := range strings.Lines(string(raw)) {
			versions = append(versions, strings.TrimSpace(line))
		}
		return versions, nil
	}
	assets, err := svc.AssetsUnder(ctx, leaf, escapedModule+versionsDir)
	if err != nil {
		return nil, err
	}
	// A version is listed once its three files are there, whatever order they were sent in.
	files := map[string]int{}
	for _, a := range assets {
		if f, ok := parseVersionFile(a.Path); ok {
			files[f.version]++
			if files[f.version] == len(contentTypes) {
				versions = append(versions, f.version)
			}
		}
	}
	return versions, nil
}
