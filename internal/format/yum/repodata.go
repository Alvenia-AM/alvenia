// SPDX-License-Identifier: EUPL-1.2

package yum

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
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

// metadataKinds are the files repomd.xml lists, in its order.
var metadataKinds = []string{"primary", "filelists", "other"}

// primaryFile is the paths primary.xml lists, as createrepo does: those a dependency most often names.
var primaryFile = regexp.MustCompile(`^(/etc/|.*bin/|/usr/lib/sendmail$)`)

// listed is a package as the metadata describes it.
type listed struct {
	rpmPackage
	path   string
	size   int64
	digest string
	stored time.Time
}

// esc escapes s as XML text or attribute value.
func esc(
	s string,
) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// version writes the version element of p.
func version(
	p rpmPackage,
) string {
	return `<version epoch="` + esc(p.Epoch) + `" ver="` + esc(p.Version) + `" rel="` + esc(p.Release) + `"/>`
}

// entries writes a dependency list of primary.xml, nothing when it is empty.
func entries(
	element string,
	deps []dependency,
) string {
	if len(deps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<rpm:" + element + ">")
	for _, d := range deps {
		b.WriteString(`<rpm:entry name="` + esc(d.Name) + `"`)
		if d.Flags != "" {
			b.WriteString(` flags="` + esc(d.Flags) + `" epoch="` + esc(d.Epoch) + `" ver="` + esc(d.Version) + `"`)
			if d.Release != "" {
				b.WriteString(` rel="` + esc(d.Release) + `"`)
			}
		}
		if d.Pre {
			b.WriteString(` pre="1"`)
		}
		b.WriteString("/>")
	}
	b.WriteString("</rpm:" + element + ">")
	return b.String()
}

// fileElement writes a file of a list, marked when a directory.
func fileElement(
	f file,
) string {
	if f.Dir {
		return `<file type="dir">` + esc(f.Path) + "</file>"
	}
	return "<file>" + esc(f.Path) + "</file>"
}

// primary writes p's entry of primary.xml.
func (p listed) primary() string {
	var b strings.Builder
	b.WriteString(`<package type="rpm"><name>` + esc(p.Name) + "</name><arch>" + esc(p.Arch) + "</arch>" + version(p.rpmPackage) +
		`<checksum type="sha256" pkgid="YES">` + p.digest + "</checksum><summary>" + esc(p.Summary) + "</summary><description>" +
		esc(p.Description) + "</description><packager>" + esc(p.Packager) + "</packager><url>" + esc(p.URL) + "</url>" +
		`<time file="` + strconv.FormatInt(p.stored.Unix(), 10) + `" build="` + strconv.FormatInt(p.BuildTime, 10) + `"/>` +
		`<size package="` + strconv.FormatInt(p.size, 10) + `" installed="` + strconv.FormatInt(p.Installed, 10) + `" archive="` + strconv.FormatInt(p.Archive, 10) + `"/>` +
		`<location href="` + esc(p.path) + `"/><format><rpm:license>` + esc(p.License) + "</rpm:license><rpm:vendor>" + esc(p.Vendor) +
		"</rpm:vendor><rpm:group>" + esc(p.Group) + "</rpm:group><rpm:buildhost>" + esc(p.BuildHost) + "</rpm:buildhost><rpm:sourcerpm>" +
		esc(p.SourceRPM) + `</rpm:sourcerpm><rpm:header-range start="` + strconv.FormatInt(p.HeaderStart, 10) + `" end="` +
		strconv.FormatInt(p.HeaderEnd, 10) + `"/>`)
	b.WriteString(entries("provides", p.Provides))
	b.WriteString(entries("requires", p.Requires))
	b.WriteString(entries("conflicts", p.Conflicts))
	b.WriteString(entries("obsoletes", p.Obsoletes))
	for _, f := range p.Files {
		if primaryFile.MatchString(f.Path) {
			b.WriteString(fileElement(f))
		}
	}
	b.WriteString("</format></package>\n")
	return b.String()
}

// repomdFile is repomd.xml, under its name in a repository's set.
const repomdFile = "repomd.xml"

// readRepodata returns the metadata of repo, repomd.xml and the files it lists by their name under repodata/,
// computed once per state of its packages.
func readRepodata(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
) (snapshot.Set, error) {
	return svc.Snapshot(ctx, repo, "repodata", "Packages/", func(ctx context.Context) (snapshot.Set, error) {
		return computeRepodata(ctx, svc, repo)
	})
}

// computeRepodata computes the metadata of repo from the packages it holds. Each file it lists is named by its
// digest, as createrepo names them: a client that read repomd.xml before a package arrived still finds them.
func computeRepodata(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
) (snapshot.Set, error) {
	assets, err := svc.IndexedUnder(ctx, repo, "Packages/")
	if err != nil {
		return nil, err
	}
	packages := make([]listed, 0, len(assets))
	// An empty repository dates from the epoch rather than before it.
	newest := time.Unix(0, 0)
	for _, a := range assets {
		p := listed{path: a.Path, size: a.Size, digest: string(a.Digest), stored: a.CreatedAt}
		if err := json.Unmarshal(a.Attributes, &p.rpmPackage); err != nil {
			return nil, fmt.Errorf("package %s in %s: %w", a.Path, repo.Name, err)
		}
		packages = append(packages, p)
		if a.CreatedAt.After(newest) {
			newest = a.CreatedAt
		}
	}
	slices.SortFunc(packages, func(a, b listed) int {
		return strings.Compare(a.path, b.path)
	})
	count := strconv.Itoa(len(packages))
	var primary, filelists, other bytes.Buffer
	primary.WriteString(xml.Header + `<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="` + count + "\">\n")
	filelists.WriteString(xml.Header + `<filelists xmlns="http://linux.duke.edu/metadata/filelists" packages="` + count + "\">\n")
	other.WriteString(xml.Header + `<otherdata xmlns="http://linux.duke.edu/metadata/other" packages="` + count + "\">\n")
	for _, p := range packages {
		primary.WriteString(p.primary())
		id := `<package pkgid="` + p.digest + `" name="` + esc(p.Name) + `" arch="` + esc(p.Arch) + `">` + version(p.rpmPackage)
		filelists.WriteString(id)
		for _, f := range p.Files {
			filelists.WriteString(fileElement(f))
		}
		filelists.WriteString("</package>\n")
		other.WriteString(id + "</package>\n")
	}
	primary.WriteString("</metadata>\n")
	filelists.WriteString("</filelists>\n")
	other.WriteString("</otherdata>\n")
	open := map[string][]byte{"primary": primary.Bytes(), "filelists": filelists.Bytes(), "other": other.Bytes()}
	set := snapshot.Set{}
	stamp := strconv.FormatInt(newest.Unix(), 10)
	var repomd strings.Builder
	repomd.WriteString(xml.Header + `<repomd xmlns="http://linux.duke.edu/metadata/repo" xmlns:rpm="http://linux.duke.edu/metadata/rpm">` +
		"\n<revision>" + stamp + "</revision>\n")
	for _, kind := range metadataKinds {
		gz, err := archive.Gzip(open[kind])
		if err != nil {
			return nil, err
		}
		digest := sha256Hex(gz)
		name := digest + "-" + kind + ".xml.gz"
		set[name] = gz
		repomd.WriteString(`<data type="` + kind + `"><checksum type="sha256">` + digest + `</checksum><open-checksum type="sha256">` +
			sha256Hex(open[kind]) + `</open-checksum><location href="repodata/` + name + `"/><timestamp>` + stamp + "</timestamp><size>" +
			strconv.Itoa(len(gz)) + "</size><open-size>" + strconv.Itoa(len(open[kind])) + "</open-size></data>\n")
	}
	repomd.WriteString("</repomd>\n")
	set[repomdFile] = []byte(repomd.String())
	return set, nil
}

// sha256Hex is the SHA-256 of data in hex, as repomd.xml lists it.
func sha256Hex(
	data []byte,
) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// listedFile matches a file repomd.xml lists: <digest>-<kind>.xml.gz, of a kind of metadataKinds.
var listedFile = regexp.MustCompile(`^[0-9a-f]{64}-(?:` + strings.Join(metadataKinds, "|") + `)\.xml\.gz$`)

// serveRepodata answers a file of repodata/ of a hosted repository: repomd.xml, its signature repomd.xml.asc,
// and the files it lists, found by their name in the metadata a client read even once a package has changed it.
func serveRepodata(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	name string,
) {
	// A name repomd.xml cannot list computes nothing.
	if name != repomdFile && name != repomdFile+".asc" && !listedFile.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	set, err := readRepodata(r.Context(), svc, repo)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	var body []byte
	contentType := "text/xml; charset=utf-8"
	switch name {
	case repomdFile:
		body = set[repomdFile]
	case repomdFile + ".asc":
		keys, err := svc.SigningKeys(r.Context(), repo)
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		if body, err = signing.Detached(keys, set[repomdFile], signing.Armored); err != nil {
			svc.WriteError(w, r, err)
			return
		}
		contentType = "application/pgp-signature"
	default:
		// A listed file: the current set is read above, so the lookup sees it and the earlier ones still kept.
		var ok bool
		if body, ok = svc.SnapshotNamed(repo, "repodata", name); !ok {
			http.NotFound(w, r)
			return
		}
		contentType = "application/gzip"
	}
	w.Header().Set("Content-Type", contentType)
	// ServeContent answers HEAD, ranges and conditions; no time is given, as an index has none of its own.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}
