// SPDX-License-Identifier: EUPL-1.2

// Package nuget serves NuGet feeds by the V3 protocol: a client reads index.json, the service index, then its
// package base address, where each package has an index.json of versions and, per version, its .nupkg and
// .nuspec, all named in lowercase.
//
// A hosted feed receives a package by dotnet nuget push, a multipart PUT at api/v2/package, once per version,
// and keeps the normalized version as the .nupkg's attributes, from which the version lists are computed. A
// proxy, of nuget.org in the quick start, fetches from the package base address its remote's service index
// gives. A group merges the version lists of its feeds. Searching, listing and deleting are not served.
package nuget

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	serviceIndex = "index.json"
	base         = "v3-flatcontainer/"
	publish      = "api/v2/package"
)

var (
	idPattern = regexp.MustCompile(`^\w+(?:[.-]\w+)*$`)
	// semver is a NuGet version: two to four numbers, a prerelease label and build metadata, both optional.
	semver = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?(?:\.(\d+))?(-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z.-]+)?$`)
)

// validID is NuGet's rule for a package id: words joined by dots or dashes, 100 characters at most.
func validID(
	id string,
) bool {
	return len(id) <= 100 && idPattern.MatchString(id)
}

// canonicalID is a valid id as the package base address names it, in lowercase.
func canonicalID(
	id string,
) bool {
	return validID(id) && id == strings.ToLower(id)
}

// Format is the NuGet format.
type Format struct{}

var (
	_ core.Format  = Format{}
	_ core.Fetcher = Format{}
)

func (Format) Name() string {
	return "nuget"
}

// Mutable is true for the service index and the version lists: a package never changes.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasSuffix(p, "/"+serviceIndex) || p == serviceIndex
}

// normalize gives the form NuGet files a version under: numbers without leading zeros, at least three of
// them, a fourth only when not zero, the label lowercased and build metadata dropped.
func normalize(
	version string,
) (string, bool) {
	m := semver.FindStringSubmatch(version)
	if m == nil {
		return "", false
	}
	var numbers [4]uint64
	for i, n := range m[1:5] {
		if n == "" {
			continue
		}
		v, err := strconv.ParseUint(n, 10, 31)
		if err != nil {
			return "", false
		}
		numbers[i] = v
	}
	parts := []string{strconv.FormatUint(numbers[0], 10), strconv.FormatUint(numbers[1], 10), strconv.FormatUint(numbers[2], 10)}
	if numbers[3] != 0 {
		parts = append(parts, strconv.FormatUint(numbers[3], 10))
	}
	return strings.Join(parts, ".") + strings.ToLower(m[5]), true
}

// nupkgPath is where a version's .nupkg is kept, under the package base address.
func nupkgPath(
	id string,
	version string,
) string {
	id = strings.ToLower(id)
	return base + id + "/" + version + "/" + id + "." + version + ".nupkg"
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, _ string) {
		// What the file handler serves at a package's path, as it answers any other method.
		w.Header().Set("Allow", "GET, HEAD, DELETE")
		http.Error(w, "dotnet nuget push sends packages to "+publish, http.StatusMethodNotAllowed)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		// The client adds a slash to the address the service index gives.
		case strings.TrimSuffix(p, "/") == publish && r.Method == http.MethodPut:
			push(w, r, repo, svc)
		case read && p == serviceIndex:
			serveIndex(w, r, repo)
		case read && strings.HasPrefix(p, base) && strings.HasSuffix(p, "/"+serviceIndex):
			serveVersions(w, r, repo, svc, strings.TrimSuffix(strings.TrimPrefix(p, base), "/"+serviceIndex))
		case read && strings.HasPrefix(p, base) && strings.HasSuffix(p, ".nuspec"):
			serveNuspec(w, r, repo, svc, p)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// serveIndex answers the service index: where packages are read and pushed.
func serveIndex(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
) {
	address := core.BaseURL(r) + core.Address(repo.Organization, repo.Name)
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	resources := []map[string]string{{"@id": address + base, "@type": "PackageBaseAddress/3.0.0"}}
	if repo.Type == meta.Hosted {
		resources = append(resources, map[string]string{"@id": address + publish, "@type": "PackagePublish/2.0.0"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"version": "3.0.0", "resources": resources})
}
