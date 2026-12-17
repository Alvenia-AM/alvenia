// SPDX-License-Identifier: EUPL-1.2

package swift

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// maxMetadata bounds a release's metadata, and maxSignature its archive's signature.
	maxMetadata  = 1 << 20
	maxSignature = 64 << 10
	// maxManifests bounds the manifests of a release: Package.swift and one per version of Swift.
	maxManifests = 32
	// maxDocument bounds a list or a description a proxy reads from its remote.
	maxDocument = 16 << 20
)

// stored is what a release keeps as its archive's attributes, the registry's answers being made of it.
type stored struct {
	ID              string            `json:"id"`
	Version         string            `json:"version"`
	Checksum        string            `json:"checksum"`
	Metadata        json.RawMessage   `json:"metadata,omitempty"`
	Signature       string            `json:"signature,omitempty"`
	SignatureFormat string            `json:"signature_format,omitempty"`
	PublishedAt     time.Time         `json:"published_at"`
	Manifests       map[string]string `json:"manifests"`
}

func isNotFound(
	err error,
) bool {
	return errors.Is(err, core.ErrNotFound)
}

// releasesIn lists the versions a leaf holds: a hosted repository's from its archives, a proxy's from its
// remote, a release the remote marks with a problem being none.
func releasesIn(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	t target,
) ([]string, error) {
	if leaf.Type == meta.Proxy {
		raw, err := remoteDocument(ctx, svc, leaf, t.key())
		if err != nil {
			return nil, err
		}
		var list struct {
			Releases map[string]struct {
				Problem json.RawMessage `json:"problem"`
			} `json:"releases"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("%w: the releases of %s from %s: %w", core.ErrRemote, t.id(), leaf.Name, err)
		}
		var versions []string
		for v, entry := range list.Releases {
			if entry.Problem == nil && validVersion.MatchString(v) {
				versions = append(versions, v)
			}
		}
		return versions, nil
	}
	assets, err := svc.IndexedUnder(ctx, leaf, t.key()+"/")
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0, len(assets))
	for _, a := range assets {
		var s stored
		if err := json.Unmarshal(a.Attributes, &s); err != nil {
			return nil, fmt.Errorf("release %s in %s: %w", a.Path, leaf.Name, err)
		}
		versions = append(versions, s.Version)
	}
	return versions, nil
}

// listReleases answers the releases of a package, those of every member of a group, the highest linked as the
// latest version.
func listReleases(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	t target,
) {
	var versions []string
	err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := releasesIn(r.Context(), svc, leaf, t)
		for _, v := range found {
			if !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
		return err
	})
	if err != nil {
		writeErr(w, r, svc, err, "package")
		return
	}
	if len(versions) == 0 {
		problem(w, http.StatusNotFound, "package "+t.id()+" not found")
		return
	}
	slices.SortFunc(versions, func(a, b string) int {
		return compareVersions(b, a)
	})
	listed := make(map[string]struct{}, len(versions))
	for _, v := range versions {
		listed[v] = struct{}{}
	}
	w.Header().Set("Link", "<"+releaseURL(r, repo, t, versions[0])+`>; rel="latest-version"`)
	core.WriteJSON(w, r, map[string]any{"releases": listed})
}

// releaseURL is the address of the release version of t's package in repo.
func releaseURL(
	r *http.Request,
	repo meta.Repository,
	t target,
	version string,
) string {
	return core.BaseURL(r) + core.Address(repo.Organization, repo.Name) + t.scope + "/" + t.name + "/" + version
}

// compareVersions orders two semantic versions by precedence: their numbers, then a release above its
// pre-releases, which compare as text.
func compareVersions(
	a string,
	b string,
) int {
	coreA, preA, _ := strings.Cut(strings.SplitN(a, "+", 2)[0], "-")
	coreB, preB, _ := strings.Cut(strings.SplitN(b, "+", 2)[0], "-")
	numbersA, numbersB := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := range min(len(numbersA), len(numbersB)) {
		x, _ := strconv.Atoi(numbersA[i])
		y, _ := strconv.Atoi(numbersB[i])
		if x != y {
			return x - y
		}
	}
	switch {
	case preA == preB:
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	default:
		return strings.Compare(preA, preB)
	}
}

// heldRelease reads what a hosted repository keeps of a release.
func heldRelease(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	t target,
) (stored, error) {
	a, err := svc.AssetAt(ctx, leaf, t.archivePath())
	if err != nil {
		return stored{}, err
	}
	var s stored
	if err := json.Unmarshal(a.Attributes, &s); err != nil {
		return stored{}, fmt.Errorf("release %s in %s: %w", a.Path, leaf.Name, err)
	}
	return s, nil
}

// describeRelease answers a release's description: from the first member holding it, a proxy's as its
// remote wrote it.
func describeRelease(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	t target,
) {
	var body any
	err := svc.FirstLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		if leaf.Type == meta.Proxy {
			raw, err := remoteDocument(r.Context(), svc, leaf, t.key()+"/"+t.version)
			body = json.RawMessage(raw)
			return err
		}
		s, err := heldRelease(r.Context(), svc, leaf, t)
		if err != nil {
			return err
		}
		resource := map[string]any{"name": "source-archive", "type": "application/zip", "checksum": s.Checksum}
		if s.Signature != "" {
			resource["signing"] = map[string]string{"signatureBase64Encoded": s.Signature, "signatureFormat": s.SignatureFormat}
		}
		metadata := s.Metadata
		if metadata == nil {
			metadata = json.RawMessage("{}")
		}
		body = map[string]any{
			"id":          s.ID,
			"version":     s.Version,
			"resources":   []any{resource},
			"metadata":    metadata,
			"publishedAt": s.PublishedAt.UTC().Format(time.RFC3339Nano),
		}
		return nil
	})
	if err != nil {
		writeErr(w, r, svc, err, "release")
		return
	}
	core.WriteJSON(w, r, body)
}

// manifestName is the manifest file a request asks for: Package.swift, or the one for ?swift-version=.
func manifestName(
	r *http.Request,
) (string, bool) {
	v := r.URL.Query().Get("swift-version")
	if v == "" {
		return "Package.swift", true
	}
	name := "Package@swift-" + v + ".swift"
	return name, versionedManifest.MatchString(name)
}

// serveManifest answers a release's manifest. A hosted release links each manifest for a version of Swift,
// and redirects a request for a version it has none for to Package.swift, as the specification asks.
func serveManifest(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	t target,
) {
	name, ok := manifestName(r)
	if !ok {
		problem(w, http.StatusBadRequest, "swift-version is a version of Swift, such as 5.9")
		return
	}
	var content string
	var alternates []string
	err := svc.FirstLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		if leaf.Type == meta.Proxy {
			raw, err := remoteDocument(r.Context(), svc, leaf, t.key()+"/"+t.version+"/"+name)
			content = string(raw)
			return err
		}
		s, err := heldRelease(r.Context(), svc, leaf, t)
		if err != nil {
			return err
		}
		content, ok = s.Manifests[name]
		for _, file := range slices.Sorted(maps.Keys(s.Manifests)) {
			if m := versionedManifest.FindStringSubmatch(file); m != nil {
				alternates = append(alternates, "<"+releaseURL(r, repo, t, t.version)+"/Package.swift?swift-version="+m[1]+`>; rel="alternate"; filename="`+
					file+`"; swift-tools-version="`+toolsVersion(s.Manifests[file])+`"`)
			}
		}
		return nil
	})
	switch {
	case err != nil:
		writeErr(w, r, svc, err, "release")
		return
	case !ok:
		w.Header().Set("Location", releaseURL(r, repo, t, t.version)+"/Package.swift")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	if len(alternates) > 0 {
		w.Header().Set("Link", strings.Join(alternates, ", "))
	}
	w.Header().Set("Content-Type", "text/x-swift")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "public, immutable")
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
}

// toolsVersion is the Swift tools version a manifest's first line declares, such as 5.9.
func toolsVersion(
	manifest string,
) string {
	first, _, _ := strings.Cut(manifest, "\n")
	_, v, ok := strings.Cut(first, "swift-tools-version:")
	if !ok {
		return ""
	}
	v, _, _ = strings.Cut(strings.TrimSpace(v), ";")
	return strings.TrimSpace(v)
}

// serveArchive answers a release's source archive, from the first member holding it.
func serveArchive(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	t target,
) {
	var content core.Content
	err := svc.FirstLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		var err error
		content, err = svc.Stream(r.Context(), leaf, t.archivePath())
		return err
	})
	if err != nil {
		writeErr(w, r, svc, err, "release")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+t.name+"-"+t.version+`.zip"`)
	w.Header().Set("Cache-Control", "public, immutable")
	svc.ServeContent(w, r, content)
}

// identifiers answers that no URL maps to a package: Alvenia cannot check who owns a repository a release
// names, which the specification asks before mapping it.
func identifiers(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.URL.Query().Get("url") == "" {
		problem(w, http.StatusBadRequest, "name a url")
		return
	}
	problem(w, http.StatusNotFound, "no package identifier is registered for this url")
}

// publish stores a release swift package-registry publish sends: the source archive, holding Package.swift at
// its top or in its one top folder, then the metadata and the archive's signature, once per version.
func publish(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	t target,
) {
	if repo.Type != meta.Hosted {
		problem(w, http.StatusMethodNotAllowed, "publish to a hosted repository")
		return
	}
	form, err := r.MultipartReader()
	if err != nil {
		problem(w, http.StatusUnsupportedMediaType, "send the release as multipart/form-data")
		return
	}
	s := stored{ID: t.id(), Version: t.version, SignatureFormat: r.Header.Get("X-Swift-Package-Signature-Format"), PublishedAt: time.Now()}
	var spooled *core.Spooled
	defer func() {
		if spooled != nil {
			_ = spooled.Close()
		}
	}()
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			svc.BadBody(w, r, "release", err)
			return
		}
		body := decoded(part)
		switch part.FormName() {
		case "source-archive":
			if spooled, err = core.Spool(body); err != nil {
				svc.BadBody(w, r, "source archive", err)
				return
			}
		case "metadata":
			raw, err := io.ReadAll(io.LimitReader(body, maxMetadata+1))
			var object map[string]json.RawMessage
			if err != nil || len(raw) > maxMetadata || json.Unmarshal(raw, &object) != nil {
				problem(w, http.StatusUnprocessableEntity, "the metadata is no JSON object of at most 1 MiB")
				return
			}
			s.Metadata = raw
		case "source-archive-signature":
			raw, err := io.ReadAll(io.LimitReader(body, maxSignature+1))
			if err != nil || len(raw) > maxSignature {
				problem(w, http.StatusUnprocessableEntity, "the signature passes 64 KiB")
				return
			}
			s.Signature = base64.StdEncoding.EncodeToString(raw)
		}
	}
	if spooled == nil {
		problem(w, http.StatusUnprocessableEntity, "the release holds no source-archive")
		return
	}
	if s.Manifests, err = manifests(spooled); err != nil {
		problem(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if s.Checksum, err = checksum(spooled); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	attributes, err := json.Marshal(s)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        t.archivePath(),
		ContentType: "application/zip",
		Component:   &meta.ComponentKey{Namespace: strings.ToLower(t.scope), Name: strings.ToLower(t.name), Version: t.version},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		problem(w, http.StatusConflict, "a release with version "+t.version+" already exists")
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.Header().Set("Location", releaseURL(r, repo, t, t.version))
		w.WriteHeader(http.StatusCreated)
	}
}

// decoded is a part's content, decoded from base64 when it says so; quoted-printable the reader decodes.
func decoded(
	part *multipart.Part,
) io.Reader {
	if strings.EqualFold(part.Header.Get("Content-Transfer-Encoding"), "base64") {
		return base64.NewDecoder(base64.StdEncoding, part)
	}
	return part
}

// manifests reads the manifests of a source archive, by file name: Package.swift and those for a version of
// Swift, at its top or in its one top folder, as swift package archive-source lays them.
func manifests(
	spooled *core.Spooled,
) (map[string]string, error) {
	files, err := archive.ZipFiles(spooled, spooled.Size, func(name string) bool {
		base := path.Base(name)
		return strings.Count(name, "/") <= 1 && (base == "Package.swift" || versionedManifest.MatchString(base))
	}, maxManifests)
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	folder := ""
	for name, content := range files {
		if dir := path.Dir(name); folder == "" || folder == dir {
			folder = dir
		} else {
			return nil, errors.New("the manifests of the source archive are in several folders")
		}
		found[path.Base(name)] = string(content)
	}
	if _, ok := found["Package.swift"]; !ok {
		return nil, errors.New("package doesn't contain a valid manifest (Package.swift) file")
	}
	return found, nil
}

// checksum is the SHA-256 of the archive in hex, as swift package compute-checksum gives it.
func checksum(
	spooled *core.Spooled,
) (string, error) {
	if err := spooled.Rewind(); err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(h, spooled); err != nil {
		return "", fmt.Errorf("checksum the source archive: %w", err)
	}
	if err := spooled.Rewind(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// remoteDocument reads what a proxy keeps at p, fetched from its remote, refusing it past maxDocument.
func remoteDocument(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	p string,
) ([]byte, error) {
	c, err := svc.Get(ctx, proxy, p)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxDocument+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: read %s of %s: %w", core.ErrRemote, p, proxy.Name, err)
	case len(raw) > maxDocument:
		return nil, fmt.Errorf("%w: %s of %s passes %d MiB", core.ErrRemote, p, proxy.Name, maxDocument>>20)
	}
	return raw, nil
}

// Fetch asks the remote registry for a path a proxy keeps, with the media type of what it asks: a manifest for
// a version of Swift, kept as Package@swift-<version>.swift, is asked as Package.swift?swift-version=.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	accept := "application/vnd.swift.registry.v1+json"
	remotePath := p
	dir, file := path.Split(p)
	switch {
	case strings.HasSuffix(p, ".zip"):
		accept = "application/vnd.swift.registry.v1+zip"
	case file == "Package.swift":
		accept = "application/vnd.swift.registry.v1+swift"
	case versionedManifest.MatchString(file):
		accept = "application/vnd.swift.registry.v1+swift"
		remotePath = dir + "Package.swift?swift-version=" + versionedManifest.FindStringSubmatch(file)[1]
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(repo.RemoteURL, "/")+"/"+remotePath, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request %s: %w", core.ErrRemote, p, err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", core.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", core.ErrRemote, p, err)
	}
	return resp, nil
}
