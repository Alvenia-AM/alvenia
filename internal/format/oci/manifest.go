// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxManifest bounds a manifest upload; real ones are a few KiB.
const maxManifest = 4 << 20

func errorsIsNotFound(
	err error,
) bool {
	return errors.Is(err, core.ErrNotFound)
}

func manifestPath(
	image string,
	ref string,
) string {
	return image + "/manifests/" + ref
}

func blobPath(
	image string,
	digest string,
) string {
	return image + "/blobs/" + digest
}

func getManifest(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	c, err := svc.Get(r.Context(), repo, manifestPath(rt.Image, rt.Ref))
	if err != nil {
		writeErr(w, r, svc, err, "MANIFEST_UNKNOWN")
		return
	}
	w.Header().Set(digestHeader, digestPrefix+string(c.Asset.Digest))
	svc.ServeContent(w, r, c)
}

func putManifest(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxManifest+1))
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if len(body) > maxManifest || !json.Valid(body) {
		fail(w, http.StatusBadRequest, "MANIFEST_INVALID", "manifest is not JSON or too large")
		return
	}
	sum := sha256.Sum256(body)
	digest := digestPrefix + hex.EncodeToString(sum[:])
	isDigest := strings.HasPrefix(rt.Ref, digestPrefix)
	if isDigest && rt.Ref != digest {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "manifest digest is "+digest)
		return
	}
	if !isDigest && !validTag(rt.Ref) {
		fail(w, http.StatusBadRequest, "TAG_INVALID", "invalid tag")
		return
	}
	ct := r.Header.Get("Content-Type")
	attributes, subject, err := referrerOf(body, ct)
	if err != nil {
		fail(w, http.StatusBadRequest, "MANIFEST_INVALID", err.Error())
		return
	}
	component := &meta.ComponentKey{Name: rt.Image, Version: rt.Ref}
	// The manifest by digest carries what the referrers of its subject list; a tag of it repeats nothing.
	uploads := []core.Upload{{Path: manifestPath(rt.Image, digest), ContentType: ct, Component: component, Attributes: attributes}}
	if !isDigest {
		uploads = append(uploads, core.Upload{Path: manifestPath(rt.Image, rt.Ref), ContentType: ct, Component: component})
	}
	for _, u := range uploads {
		if _, err := svc.Store(r.Context(), repo, u, bytes.NewReader(body)); err != nil {
			svc.WriteError(w, r, err)
			return
		}
	}
	if subject != "" {
		w.Header().Set("OCI-Subject", subject)
	}
	w.Header().Set("Location", registryPath(repo, manifestPath(rt.Image, digest)))
	w.Header().Set(digestHeader, digest)
	w.WriteHeader(http.StatusCreated)
}

// validTag accepts the tags of the distribution spec: [A-Za-z0-9_][A-Za-z0-9._-]{0,127}.
func validTag(
	tag string,
) bool {
	if tag == "" || len(tag) > 128 || tag[0] == '.' || tag[0] == '-' {
		return false
	}
	for _, c := range tag {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("._-", c) {
			return false
		}
	}
	return true
}

func getBlob(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	if !validDigest(rt.Ref) {
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
		return
	}
	c, err := svc.Stream(r.Context(), repo, blobPath(rt.Image, rt.Ref))
	if err != nil {
		writeErr(w, r, svc, err, "BLOB_UNKNOWN")
		return
	}
	w.Header().Set(digestHeader, rt.Ref)
	svc.ServeContent(w, r, c)
}

type tagList struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
}

// listTags lists the tags the repository itself holds for an image.
func listTags(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	entries, err := svc.List(r.Context(), repo, rt.Image+"/manifests/")
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	tags := []string{}
	for _, e := range entries {
		if !e.Dir && !strings.HasPrefix(e.Name, digestPrefix) {
			tags = append(tags, e.Name)
		}
	}
	if len(tags) == 0 {
		fail(w, http.StatusNotFound, "NAME_UNKNOWN", "no tag")
		return
	}
	sort.Strings(tags)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(tagList{Name: rt.Image, Tags: tags})
}
