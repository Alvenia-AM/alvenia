// SPDX-License-Identifier: EUPL-1.2

package nuget

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteList bounds a proxied version list or service index; the largest stay far under 1 MiB.
const maxRemoteList = 4 << 20

// serveVersions answers the version list of package id: the versions each feed repo stands for holds, the
// first listing a version winning.
func serveVersions(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	id string,
) {
	if !canonicalID(id) {
		http.NotFound(w, r)
		return
	}
	var versions []string
	seen := map[string]bool{}
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := versionsOf(r.Context(), svc, leaf, id)
		if err != nil {
			return err
		}
		for _, v := range found {
			if v = strings.ToLower(v); v != "" && !seen[v] {
				seen[v] = true
				versions = append(versions, v)
			}
		}
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	// A package no feed knows is a 404, as NuGet expects.
	if len(versions) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string][]string{"versions": versions})
}

// versionsOf reads the versions a hosted feed holds of a package, or a proxy's cached list.
func versionsOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	id string,
) ([]string, error) {
	if leaf.Type == meta.Proxy {
		raw, err := readCached(ctx, svc, leaf, base+id+"/"+serviceIndex, maxRemoteList)
		if err != nil {
			return nil, err
		}
		var list struct {
			Versions []string `json:"versions"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("%w: the versions of %s in %s: %w", core.ErrRemote, id, leaf.Name, err)
		}
		return list.Versions, nil
	}
	nupkgs, err := svc.IndexedUnder(ctx, leaf, base+id+"/")
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0, len(nupkgs))
	for _, a := range nupkgs {
		var attrs attributes
		if err := json.Unmarshal(a.Attributes, &attrs); err != nil {
			return nil, fmt.Errorf("package %s in %s: %w", a.Path, leaf.Name, err)
		}
		versions = append(versions, attrs.Version)
	}
	return versions, nil
}

// serveNuspec answers a version's .nuspec, at <id>/<version>/<id>.nuspec: kept in a hosted feed with the
// package, fetched by a proxy.
func serveNuspec(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	rest, ok := strings.CutPrefix(p, base)
	parts := strings.Split(rest, "/")
	if !ok || !packagePath(rest) || len(parts) != 3 || parts[2] != parts[0]+".nuspec" {
		http.NotFound(w, r)
		return
	}
	nupkg := nupkgPath(parts[0], parts[1])
	var spec []byte
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		if spec != nil {
			return nil
		}
		if leaf.Type == meta.Proxy {
			raw, err := readCached(r.Context(), svc, leaf, p, archive.MaxFile)
			// As a hosted record of none, an empty .nuspec is none to serve.
			if len(raw) > 0 {
				spec = raw
			}
			return err
		}
		held, err := svc.IndexedUnder(r.Context(), leaf, nupkg)
		if err != nil {
			return err
		}
		for _, a := range held {
			if a.Path != nupkg {
				continue
			}
			var attrs attributes
			if err := json.Unmarshal(a.Attributes, &attrs); err != nil {
				return fmt.Errorf("package %s in %s: %w", a.Path, leaf.Name, err)
			}
			// A record of no .nuspec holds none to serve.
			if attrs.Nuspec != "" {
				spec = []byte(attrs.Nuspec)
			}
		}
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if spec == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(spec)
}

// readCached reads what a proxy caches at p, refusing more than limit rather than cutting it.
func readCached(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	p string,
	limit int64,
) ([]byte, error) {
	c, err := svc.Get(ctx, leaf, p)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	return readBounded(c.Body, limit, p+" of "+leaf.Name)
}

// readBounded reads what a remote sent, refusing more than limit rather than cutting it.
func readBounded(
	body io.Reader,
	limit int64,
	what string,
) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", core.ErrRemote, what, err)
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%w: %s is larger than %d MiB", core.ErrRemote, what, limit>>20)
	}
	return raw, nil
}

// Fetch maps the service index to the remote's, and a version list or file under the package base address to
// the base address the remote's service index gives; any other path is not the remote's to answer.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	if p == serviceIndex {
		return get(ctx, client, repo.RemoteURL)
	}
	rest, ok := strings.CutPrefix(p, base)
	if !ok || !packagePath(rest) {
		return nil, fmt.Errorf("%w: %s is no path of the package base address", core.ErrNotFound, p)
	}
	address, err := remoteBase(ctx, client, repo.RemoteURL)
	if err != nil {
		return nil, err
	}
	return get(ctx, client, address+rest)
}

// packagePath reports whether rest is <id>/index.json, <id>/<version>/<id>.<version>.nupkg or
// <id>/<version>/<id>.nuspec, in lowercase as NuGet names them.
func packagePath(
	rest string,
) bool {
	parts := strings.Split(rest, "/")
	id := parts[0]
	if !canonicalID(id) {
		return false
	}
	switch len(parts) {
	case 2:
		return parts[1] == serviceIndex
	case 3:
		version := parts[1]
		return semver.MatchString(version) && version == strings.ToLower(version) &&
			(parts[2] == id+"."+version+".nupkg" || parts[2] == id+".nuspec")
	default:
		return false
	}
}

// remoteBase reads the package base address of the service index at remote.
func remoteBase(
	ctx context.Context,
	client *http.Client,
	remote string,
) (string, error) {
	resp, err := get(ctx, client, remote)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: the service index %s answered %s", core.ErrRemote, remote, resp.Status)
	}
	raw, err := readBounded(resp.Body, maxRemoteList, "the service index "+remote)
	if err != nil {
		return "", err
	}
	var index struct {
		Resources []struct {
			ID   string `json:"@id"`
			Type string `json:"@type"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		return "", fmt.Errorf("%w: the service index %s: %w", core.ErrRemote, remote, err)
	}
	for _, res := range index.Resources {
		if res.Type == "PackageBaseAddress/3.0.0" && res.ID != "" {
			return strings.TrimSuffix(res.ID, "/") + "/", nil
		}
	}
	return "", fmt.Errorf("%w: no package base address in the service index %s", core.ErrRemote, remote)
}

func get(
	ctx context.Context,
	client *http.Client,
	target string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request %s: %w", core.ErrRemote, target, err)
	}
	req.Header.Set("User-Agent", core.UserAgent)
	return client.Do(req)
}
