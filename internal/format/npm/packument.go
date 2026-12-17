// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// jsonType is the content type of a packument.
const jsonType = "application/json"

// document is a packument, every field kept as received; only the ones this package edits are decoded.
type document map[string]json.RawMessage

func (d document) object(
	key string,
) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if raw, ok := d[key]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("packument field %s: %w", key, err)
		}
	}
	return out, nil
}

func (d document) set(
	key string,
	v any,
) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	d[key] = raw
	return nil
}

// tarballFile is the file name of a version's tarball, the last segment of its dist.tarball URL.
func tarballFile(
	version json.RawMessage,
) (string, error) {
	var v struct {
		Dist struct {
			Tarball string `json:"tarball"`
		} `json:"dist"`
	}
	if err := json.Unmarshal(version, &v); err != nil || v.Dist.Tarball == "" {
		return "", errors.New("version without dist.tarball")
	}
	return path.Base(v.Dist.Tarball), nil
}

// rewriteTarballs points every version's tarball at base, the URL of the repository asked.
func rewriteTarballs(
	doc document,
	base string,
	pkg string,
) error {
	versions, err := doc.object("versions")
	if err != nil {
		return err
	}
	for v, raw := range versions {
		var version map[string]json.RawMessage
		if err := json.Unmarshal(raw, &version); err != nil {
			return fmt.Errorf("version %s: %w", v, err)
		}
		var dist map[string]json.RawMessage
		if err := json.Unmarshal(version["dist"], &dist); err != nil {
			return fmt.Errorf("version %s dist: %w", v, err)
		}
		file, err := tarballFile(raw)
		if err != nil {
			return fmt.Errorf("version %s: %w", v, err)
		}
		if dist["tarball"], err = json.Marshal(base + "/" + pkg + "/-/" + file); err != nil {
			return err
		}
		if version["dist"], err = json.Marshal(dist); err != nil {
			return err
		}
		if versions[v], err = json.Marshal(version); err != nil {
			return err
		}
	}
	return doc.set("versions", versions)
}

// repositoryURL is the absolute URL of repo as the client reached it, proxy headers included.
func repositoryURL(
	r *http.Request,
	repo meta.Repository,
) string {
	return core.BaseURL(r) + strings.TrimSuffix(core.Address(repo.Organization, repo.Name), "/")
}

func readDocument(
	c core.Content,
) (document, error) {
	defer func() {
		_ = c.Body.Close()
	}()
	var doc document
	if err := json.NewDecoder(c.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("packument %s: %w", c.Asset.Path, err)
	}
	return doc, nil
}

// readPackument reads the packument of pkg in each repository repo stands for and merges them: the first holding
// pkg gives the other fields, and each version, date or dist-tag comes from the first that has it.
func readPackument(
	ctx context.Context,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
) (document, error) {
	var merged document
	err := svc.EachLeaf(ctx, repo, func(leaf meta.Repository) error {
		c, err := svc.Get(ctx, leaf, pkg)
		if err != nil {
			return err
		}
		doc, err := readDocument(c)
		if err != nil {
			return err
		}
		// An unpublished package keeps its packument, for its versions never to be reused, but no client finds it.
		if string(doc["versions"]) == "{}" {
			return nil
		}
		if merged == nil {
			merged = doc
			return nil
		}
		for _, key := range []string{"versions", "time", "dist-tags"} {
			into, err := merged.object(key)
			if err != nil {
				return err
			}
			from, err := doc.object(key)
			if err != nil {
				return err
			}
			for k, v := range from {
				if _, ok := into[k]; !ok {
					into[k] = v
				}
			}
			if err := merged.set(key, into); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && merged == nil {
		err = fmt.Errorf("%s in %s: %w", pkg, repo.Name, core.ErrNotFound)
	}
	return merged, err
}

func servePackument(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
) {
	doc, err := readPackument(r.Context(), repo, svc, pkg)
	if err == nil {
		err = rewriteTarballs(doc, repositoryURL(r, repo), pkg)
	}
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", jsonType)
	if r.Method == http.MethodHead {
		return
	}
	// The headers are sent: a failure here is the client going away, with nothing left to answer.
	_ = json.NewEncoder(w).Encode(doc)
}

// publication is the body of npm publish: the new versions and their tarballs, base64-encoded.
type publication struct {
	Name        string                     `json:"name"`
	Versions    map[string]json.RawMessage `json:"versions"`
	DistTags    map[string]string          `json:"dist-tags"`
	Attachments map[string]struct {
		Data string `json:"data"`
	} `json:"_attachments"`
}

// errPublish is a publication npm itself would refuse.
type errPublish struct {
	status  int
	message string
}

func (e errPublish) Error() string {
	return e.message
}

// badVersion refuses one version of a publication.
func badVersion(
	version string,
	reason string,
) errPublish {
	return errPublish{http.StatusBadRequest, "version " + version + ": " + reason}
}

func publish(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
) {
	if repo.Type != meta.Hosted {
		svc.WriteError(w, r, fmt.Errorf("publish to %s repository %s: %w", repo.Type, repo.Name, core.ErrReadOnly))
		return
	}
	var pub publication
	if err := json.NewDecoder(r.Body).Decode(&pub); err != nil {
		svc.BadBody(w, r, "publication", err)
		return
	}
	// npm deprecate and npm unpublish send the packument back changed, with no tarball.
	if len(pub.Attachments) == 0 {
		change(w, r, repo, svc, pkg, pub.Versions)
		return
	}
	err := store(r, repo, svc, pkg, pub)
	var refused errPublish
	if errors.As(err, &refused) {
		http.Error(w, refused.message, refused.status)
		return
	}
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// store saves the tarballs of a publication, then the packument holding the old and new versions, while no
// other change of the package runs: two publications of one package sent at once both keep their versions.
func store(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	pub publication,
) error {
	if pub.Name != pkg || len(pub.Versions) == 0 {
		return errPublish{http.StatusBadRequest, "the publication must name " + pkg + " and carry a version"}
	}
	return svc.Exclusive(r.Context(), repo, pkg, func() error {
		p, err := loadPackage(r.Context(), repo, svc, pkg, true)
		if err != nil {
			return err
		}
		for v, manifest := range pub.Versions {
			if p.published(v) {
				return errPublish{http.StatusForbidden, "cannot publish over the previously published version " + v}
			}
			if err := storeTarball(r, repo, svc, pkg, v, manifest, pub); err != nil {
				return err
			}
			p.versions[v] = manifest
			p.times[v] = p.now
		}
		for tag, v := range pub.DistTags {
			if p.tags[tag], err = json.Marshal(v); err != nil {
				return err
			}
		}
		return p.save(r.Context(), repo, svc)
	})
}

// stored is a package's packument as stored, its edited fields decoded, read to be changed then saved.
type stored struct {
	name     string
	doc      document
	versions map[string]json.RawMessage
	tags     map[string]json.RawMessage
	times    map[string]json.RawMessage
	// now is the time of the change, as the packument writes it.
	now json.RawMessage
}

// loadPackage reads the packument of pkg; a package never published is ErrNotFound, unless fresh allows starting one.
func loadPackage(
	ctx context.Context,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	fresh bool,
) (*stored, error) {
	p := &stored{name: pkg, doc: document{"_id": json.RawMessage(`""`), "name": json.RawMessage(`""`)}}
	switch c, err := svc.Get(ctx, repo, pkg); {
	case err == nil:
		if p.doc, err = readDocument(c); err != nil {
			return nil, err
		}
	case !fresh || !errors.Is(err, core.ErrNotFound):
		return nil, err
	}
	var err error
	if p.versions, err = p.doc.object("versions"); err != nil {
		return nil, err
	}
	if p.tags, err = p.doc.object("dist-tags"); err != nil {
		return nil, err
	}
	if p.times, err = p.doc.object("time"); err != nil {
		return nil, err
	}
	if p.now, err = json.Marshal(time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	return p, nil
}

// published reports whether version was ever published, even if unpublished since: npm never reuses a version.
func (p *stored) published(
	version string,
) bool {
	_, listed := p.versions[version]
	_, dated := p.times[version]
	return listed || (dated && version != "created" && version != "modified" && version != "unpublished")
}

// save stores the packument with its changed fields, dated now.
func (p *stored) save(
	ctx context.Context,
	repo meta.Repository,
	svc *core.Service,
) error {
	p.times["modified"] = p.now
	if _, ok := p.times["created"]; !ok {
		p.times["created"] = p.now
	}
	for key, value := range map[string]any{"_id": p.name, "name": p.name, "versions": p.versions, "dist-tags": p.tags, "time": p.times} {
		if err := p.doc.set(key, value); err != nil {
			return err
		}
	}
	body, err := json.Marshal(p.doc)
	if err != nil {
		return err
	}
	_, err = svc.Store(ctx, repo, core.Upload{Path: p.name, ContentType: jsonType}, bytes.NewReader(body))
	return err
}

func storeTarball(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	version string,
	manifest json.RawMessage,
	pub publication,
) error {
	file, err := tarballFile(manifest)
	if err != nil {
		return badVersion(version, err.Error())
	}
	if _, err := core.CleanPath(pkg + "/-/" + file); err != nil || !strings.HasSuffix(file, ".tgz") {
		return badVersion(version, "invalid tarball name "+file)
	}
	// npm names the attachment of a scoped package with its scope, "@scope/name-1.0.0.tgz".
	var data64 string
	found := false
	for key, att := range pub.Attachments {
		if path.Base(key) == file {
			data64, found = att.Data, true
		}
	}
	if !found {
		return badVersion(version, "no attachment "+file)
	}
	data, err := base64.StdEncoding.DecodeString(data64)
	if err != nil {
		return errPublish{http.StatusBadRequest, "attachment " + file + " is not base64"}
	}
	scope, name, scoped := strings.Cut(pkg, "/")
	if !scoped {
		scope, name = "", pkg
	}
	component := &meta.ComponentKey{Namespace: scope, Name: name, Version: version}
	tarball := core.Upload{
		Path:        pkg + "/-/" + file,
		ContentType: "application/octet-stream",
		Component:   component,
	}
	_, err = svc.Store(r.Context(), repo, tarball, bytes.NewReader(data))
	return err
}
