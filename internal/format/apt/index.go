// SPDX-License-Identifier: EUPL-1.2

package apt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
	"github.com/alvenia-am/alvenia/internal/snapshot"
)

// all is the architecture of a package that runs anywhere, listed with every architecture.
const all = "all"

// releaseFile is the Release, under its name in a distribution's set.
const releaseFile = "Release"

// stored is what a hosted repository keeps of a package as its attributes.
type stored struct {
	Distribution string `json:"distribution"`
	Component    string `json:"component"`
	Architecture string `json:"architecture"`
	Control      string `json:"control"`
}

// entry is a package as an index lists it.
type entry struct {
	stored
	path   string
	size   int64
	digest string
}

// text is the entry's Packages paragraph: its control fields, then where and what the file is.
func (e entry) text() string {
	return e.Control + "Filename: " + e.path + "\nSize: " + strconv.FormatInt(e.size, 10) + "\nSHA256: " + e.digest + "\n"
}

// readDistribution returns the indexes of the distribution name of repo, every list and the Release by their
// path under dists/<name>/, computed once per state of its packages; it is ErrNotFound when none is there.
func readDistribution(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
	name string,
) (snapshot.Set, error) {
	return svc.Snapshot(ctx, repo, name, poolPrefix(name), func(ctx context.Context) (snapshot.Set, error) {
		return computeDistribution(ctx, svc, repo, name)
	})
}

// poolPrefix is where the packages of the distribution name are.
func poolPrefix(
	name string,
) string {
	return "pool/" + name + "/"
}

// computeDistribution computes the indexes of the distribution name of repo from the packages it holds.
func computeDistribution(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
	name string,
) (snapshot.Set, error) {
	assets, err := svc.IndexedUnder(ctx, repo, poolPrefix(name))
	if err != nil {
		return nil, err
	}
	if len(assets) == 0 {
		return nil, fmt.Errorf("%w: no distribution %s in %s", core.ErrNotFound, name, repo.Name)
	}
	// Packages by component, then architecture.
	byComponent := map[string]map[string][]entry{}
	architectures := map[string]bool{all: true}
	for _, a := range assets {
		var e entry
		if err := json.Unmarshal(a.Attributes, &e.stored); err != nil {
			return nil, fmt.Errorf("package %s in %s: %w", a.Path, repo.Name, err)
		}
		e.path, e.size, e.digest = a.Path, a.Size, string(a.Digest)
		if byComponent[e.Component] == nil {
			byComponent[e.Component] = map[string][]entry{}
		}
		byComponent[e.Component][e.Architecture] = append(byComponent[e.Component][e.Architecture], e)
		architectures[e.Architecture] = true
	}
	set := snapshot.Set{}
	var sums strings.Builder
	for _, component := range slices.Sorted(maps.Keys(byComponent)) {
		for _, architecture := range slices.Sorted(maps.Keys(architectures)) {
			// An architecture's list holds its packages and those of all, as Debian's does; apt reads binary-all
			// too, all being among the Release's architectures.
			listed := byComponent[component][architecture]
			if architecture != all {
				listed = append(slices.Clone(listed), byComponent[component][all]...)
			}
			slices.SortFunc(listed, func(a, b entry) int {
				return strings.Compare(a.path, b.path)
			})
			var packages bytes.Buffer
			for i, e := range listed {
				if i > 0 {
					packages.WriteString("\n")
				}
				packages.WriteString(e.text())
			}
			base := component + "/binary-" + architecture + "/Packages"
			set[base] = packages.Bytes()
			gzipped, err := archive.Gzip(packages.Bytes())
			if err != nil {
				return nil, err
			}
			set[base+".gz"] = gzipped
			for _, p := range []string{base, base + ".gz"} {
				sum := sha256.Sum256(set[p])
				sums.WriteString(" " + hex.EncodeToString(sum[:]) + " " + strconv.Itoa(len(set[p])) + " " + p + "\n")
			}
		}
	}
	// Dated when computed, once per state: a deleted package never takes the date back.
	date := time.Now().UTC().Format(time.RFC1123)
	// Acquire-By-Hash has apt read each list by its digest, which finds the lists of the Release it read even
	// once a package has changed them.
	set[releaseFile] = []byte("Origin: Alvenia\nLabel: " + repo.Name + "\nSuite: " + name + "\nCodename: " + name +
		"\nDate: " + date +
		"\nArchitectures: " + strings.Join(slices.Sorted(maps.Keys(architectures)), " ") +
		"\nComponents: " + strings.Join(slices.Sorted(maps.Keys(byComponent)), " ") +
		"\nAcquire-By-Hash: yes\nSHA256:\n" + sums.String())
	return set, nil
}

// byHashPath matches a list read by its digest: <component>/binary-<architecture>/by-hash/SHA256/<digest>.
var byHashPath = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]*/binary-[a-z0-9-]+/by-hash/SHA256/([0-9a-f]{64})$`)

// serveDists answers a file of dists/<distribution>/ of a hosted repository: the Release, signed inline as
// InRelease or apart as Release.gpg, and the Packages lists, by their path or their digest.
func serveDists(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	name, file, _ := strings.Cut(strings.TrimPrefix(p, "dists/"), "/")
	if !validName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	set, err := readDistribution(r.Context(), svc, repo, name)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	var body []byte
	contentType := "text/plain; charset=utf-8"
	switch file {
	case releaseFile:
		body = set[releaseFile]
	case "InRelease", "Release.gpg":
		body, err = signRelease(r.Context(), svc, repo, set[releaseFile], file == "InRelease")
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		if file == "Release.gpg" {
			contentType = "application/pgp-signature"
		}
	default:
		var ok bool
		gzipped := strings.HasSuffix(file, ".gz")
		if m := byHashPath.FindStringSubmatch(file); m != nil {
			// The current set is computed above, so the lookup sees it and the earlier ones still kept; a list read
			// by its digest has no name to say it is compressed.
			body, ok = svc.SnapshotFile(repo, name, m[1])
			gzipped = bytes.HasPrefix(body, []byte{0x1f, 0x8b})
		} else {
			body, ok = set[file]
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if gzipped {
			contentType = "application/gzip"
		}
	}
	w.Header().Set("Content-Type", contentType)
	// ServeContent answers HEAD, ranges and conditions; no time is given, as an index has none of its own.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// signRelease signs release with every key repo signs with: inline as InRelease, or apart as Release.gpg.
func signRelease(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
	release []byte,
	inline bool,
) ([]byte, error) {
	keys, err := svc.SigningKeys(ctx, repo)
	if err != nil {
		return nil, err
	}
	if inline {
		return signing.Clear(keys, release)
	}
	return signing.Detached(keys, release, signing.Armored)
}
