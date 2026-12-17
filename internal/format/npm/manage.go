// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// auditPath is the bulk advisories API npm audit asks, since npm 7.
const auditPath = "-/npm/v1/security/advisories/bulk"

// change answers a packument npm sends back changed, or the unpublication of a whole package (no version sent).
func change(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	sent map[string]json.RawMessage,
) {
	if repo.Type != meta.Hosted {
		svc.WriteError(w, r, fmt.Errorf("change %s in %s repository %s: %w", pkg, repo.Type, repo.Name, core.ErrReadOnly))
		return
	}
	answerChange(w, r, svc, update(r, repo, svc, pkg, sent))
}

// update applies a packument npm sends back changed, as npm deprecate and npm unpublish do: a version it no
// longer lists is unpublished, its tarball deleted, and a version keeps the deprecation message it carries.
// Nothing else of a version changes, so a client cannot rewrite what a published version points at. With no
// version left, the package is unpublished: npm install no longer finds it, and its versions are never reused.
func update(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	sent map[string]json.RawMessage,
) error {
	ctx := r.Context()
	return svc.Exclusive(ctx, repo, pkg, func() error {
		p, err := loadPackage(ctx, repo, svc, pkg, false)
		if err != nil {
			return err
		}
		for v := range sent {
			if _, ok := p.versions[v]; !ok {
				return errPublish{http.StatusBadRequest, "version " + v + " is not published: npm publish sends it with its tarball"}
			}
		}
		var removed []string
		for v, manifest := range p.versions {
			change, kept := sent[v]
			if !kept {
				removed = append(removed, v)
				continue
			}
			if p.versions[v], err = deprecate(manifest, change); err != nil {
				return badVersion(v, err.Error())
			}
		}
		slices.Sort(removed)
		for _, v := range removed {
			if err := unpublish(r, repo, svc, pkg, v, p.versions[v]); err != nil {
				return err
			}
			delete(p.versions, v)
		}
		retag(p, removed)
		return p.save(ctx, repo, svc)
	})
}

// deprecate returns manifest carrying the deprecation message of change, or none when change has none.
func deprecate(
	manifest json.RawMessage,
	change json.RawMessage,
) (json.RawMessage, error) {
	var version map[string]json.RawMessage
	if err := json.Unmarshal(manifest, &version); err != nil {
		return nil, err
	}
	var sent struct {
		Deprecated string `json:"deprecated"`
	}
	if err := json.Unmarshal(change, &sent); err != nil {
		return nil, err
	}
	delete(version, "deprecated")
	if sent.Deprecated != "" {
		message, err := json.Marshal(sent.Deprecated)
		if err != nil {
			return nil, err
		}
		version["deprecated"] = message
	}
	return json.Marshal(version)
}

// unpublish deletes the tarball of a version.
func unpublish(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	version string,
	manifest json.RawMessage,
) error {
	file, err := tarballFile(manifest)
	if err != nil {
		return badVersion(version, err.Error())
	}
	return removeTarball(r, repo, svc, pkg, file)
}

// removeTarball deletes a tarball of pkg, already gone or not.
func removeTarball(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	file string,
) error {
	if err := svc.Delete(r.Context(), repo, pkg+"/-/"+file); err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	return nil
}

// retag drops the dist-tags naming a removed version; latest then names the highest version left. A package with
// no version left records when it was unpublished, and which versions it had.
func retag(
	p *stored,
	removed []string,
) {
	for tag, raw := range p.tags {
		var v string
		if json.Unmarshal(raw, &v) != nil || slices.Contains(removed, v) {
			delete(p.tags, tag)
		}
	}
	if _, ok := p.tags["latest"]; !ok {
		if highest := highestVersion(p.versions); highest != "" {
			p.tags["latest"], _ = json.Marshal(highest)
		}
	}
	if len(p.versions) == 0 && len(removed) > 0 {
		p.times["unpublished"], _ = json.Marshal(map[string]any{"time": json.RawMessage(p.now), "versions": removed})
	}
}

// highestVersion is the highest semantic version among versions, a version npm would not order coming last.
func highestVersion(
	versions map[string]json.RawMessage,
) string {
	highest := ""
	for v := range versions {
		if highest == "" || semver.Compare("v"+v, "v"+highest) > 0 {
			highest = v
		}
	}
	return highest
}

// deleteTarball answers npm unpublish deleting a version's tarball, which the packument's update already did: a
// tarball a published version still lists stays.
func deleteTarball(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	req request,
) {
	if repo.Type != meta.Hosted {
		svc.WriteError(w, r, fmt.Errorf("unpublish from %s repository %s: %w", repo.Type, repo.Name, core.ErrReadOnly))
		return
	}
	err := svc.Exclusive(r.Context(), repo, req.Package, func() error {
		p, err := loadPackage(r.Context(), repo, svc, req.Package, false)
		if err != nil {
			return err
		}
		for v, manifest := range p.versions {
			if file, _ := tarballFile(manifest); file == req.Tarball {
				return errPublish{http.StatusConflict, "version " + v + " is still published"}
			}
		}
		return removeTarball(r, repo, svc, req.Package, req.Tarball)
	})
	answerChange(w, r, svc, err)
}

// answerChange answers a change of a package: npm's own refusal, or {"ok":true}.
func answerChange(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	err error,
) {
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
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// serveDistTags answers npm dist-tag: GET lists the tags of a package, PUT points a tag at a published version,
// DELETE removes a tag but latest.
func serveDistTags(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	tag string,
) {
	if r.Method == http.MethodGet && tag == "" {
		doc, err := readPackument(r.Context(), repo, svc, pkg)
		var tags map[string]json.RawMessage
		if err == nil {
			tags, err = doc.object("dist-tags")
		}
		if err != nil {
			svc.WriteError(w, r, err)
			return
		}
		core.WriteJSON(w, r, tags)
		return
	}
	if tag == "" || (r.Method != http.MethodPut && r.Method != http.MethodDelete) {
		w.Header().Set("Allow", "GET, PUT, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if repo.Type != meta.Hosted {
		svc.WriteError(w, r, fmt.Errorf("tag in %s repository %s: %w", repo.Type, repo.Name, core.ErrReadOnly))
		return
	}
	var version string
	if r.Method == http.MethodPut {
		if err := json.NewDecoder(r.Body).Decode(&version); err != nil {
			svc.BadBody(w, r, "dist-tag", err)
			return
		}
	}
	answerChange(w, r, svc, svc.Exclusive(r.Context(), repo, pkg, func() error {
		return retarget(r, repo, svc, pkg, tag, version)
	}))
}

// retarget points tag at version, or removes it when version is empty.
func retarget(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	pkg string,
	tag string,
	version string,
) error {
	// npm refuses a tag that reads as a version, which a client would take for one.
	if semver.IsValid("v"+strings.TrimPrefix(tag, "v")) || strings.TrimSpace(tag) != tag {
		return errPublish{http.StatusBadRequest, "invalid dist-tag " + tag}
	}
	p, err := loadPackage(r.Context(), repo, svc, pkg, false)
	if err != nil {
		return err
	}
	switch {
	case version == "" && tag == "latest":
		return errPublish{http.StatusBadRequest, "the latest dist-tag cannot be removed"}
	case version == "":
		delete(p.tags, tag)
	default:
		if _, ok := p.versions[version]; !ok {
			return errPublish{http.StatusNotFound, "version " + version + " is not published"}
		}
		if p.tags[tag], err = json.Marshal(version); err != nil {
			return err
		}
	}
	return p.save(r.Context(), repo, svc)
}

// audit passes npm audit to the remote of the first proxy repo stands for, which knows the advisories; a
// repository of hosted packages only knows none.
func audit(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	leaves, err := svc.Leaves(r.Context(), repo)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	i := slices.IndexFunc(leaves, func(leaf meta.Repository) bool {
		return leaf.Type == meta.Proxy
	})
	if i < 0 {
		w.Header().Set("Content-Type", jsonType)
		_, _ = io.WriteString(w, `{}`)
		return
	}
	resp, err := svc.Forward(r.Context(), leaves[i], http.MethodPost, auditPath, r.Header, r.Body)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	for _, name := range []string{"Content-Type", "Content-Encoding"} {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
