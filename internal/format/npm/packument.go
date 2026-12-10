// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"bytes"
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
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host + strings.TrimSuffix(core.Address(repo.Organization, repo.Name), "/")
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

func servePackument(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
) {
	c, err := svc.Get(r.Context(), repo, pkg)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	doc, err := readDocument(c)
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

// store saves the tarballs of a publication, then the packument holding the old and new versions.
func store(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	pub publication,
) error {
	ctx := r.Context()
	if pub.Name != pkg || len(pub.Versions) == 0 {
		return errPublish{http.StatusBadRequest, "the publication must name " + pkg + " and carry a version"}
	}
	doc := document{"_id": json.RawMessage(`""`), "name": json.RawMessage(`""`)}
	switch c, err := svc.Get(ctx, repo, pkg); {
	case err == nil:
		if doc, err = readDocument(c); err != nil {
			return err
		}
	case !errors.Is(err, core.ErrNotFound):
		return err
	}
	versions, err := doc.object("versions")
	if err != nil {
		return err
	}
	tags, err := doc.object("dist-tags")
	if err != nil {
		return err
	}
	times, err := doc.object("time")
	if err != nil {
		return err
	}
	now, err := json.Marshal(time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	for v, manifest := range pub.Versions {
		if _, exists := versions[v]; exists {
			return errPublish{http.StatusForbidden, "cannot publish over the previously published version " + v}
		}
		if err := storeTarball(r, repo, svc, pkg, v, manifest, pub); err != nil {
			return err
		}
		versions[v] = manifest
		times[v] = now
	}
	for tag, v := range pub.DistTags {
		if tags[tag], err = json.Marshal(v); err != nil {
			return err
		}
	}
	times["modified"] = now
	if _, ok := times["created"]; !ok {
		times["created"] = now
	}
	for key, value := range map[string]any{"_id": pkg, "name": pkg, "versions": versions, "dist-tags": tags, "time": times} {
		if err := doc.set(key, value); err != nil {
			return err
		}
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = svc.Store(ctx, repo, core.Upload{Path: pkg, ContentType: jsonType}, bytes.NewReader(body))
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
