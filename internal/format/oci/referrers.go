// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// indexType is the media type of the image index the referrers API answers.
const indexType = "application/vnd.oci.image.index.v1+json"

// maxIndex bounds the referrers list a proxy reads from its remote.
const maxIndex = 4 << 20

// descriptor describes a manifest in an image index, as the referrers API lists those naming a subject.
type descriptor struct {
	MediaType    string            `json:"mediaType"`
	Digest       string            `json:"digest"`
	Size         int64             `json:"size"`
	ArtifactType string            `json:"artifactType,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
}

// referrer is what a manifest naming a subject keeps as its asset's attributes, for the referrers of the subject.
type referrer struct {
	Subject      string            `json:"subject"`
	MediaType    string            `json:"media_type"`
	ArtifactType string            `json:"artifact_type,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
}

// referrerOf reads the subject of a manifest, the attributes to keep and the subject's digest, or nothing for a
// manifest naming none. Its artifact type is its own, else its config's, as the distribution spec says.
func referrerOf(
	body []byte,
	contentType string,
) ([]byte, string, error) {
	var m struct {
		MediaType    string `json:"mediaType"`
		ArtifactType string `json:"artifactType"`
		Config       *struct {
			MediaType string `json:"mediaType"`
		} `json:"config"`
		Subject *struct {
			Digest string `json:"digest"`
		} `json:"subject"`
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", errors.New("a field of the manifest is not of the type the spec gives it")
	}
	if m.Subject == nil {
		return nil, "", nil
	}
	if !validDigest(m.Subject.Digest) {
		return nil, "", errors.New("the subject of the manifest names no sha256 digest")
	}
	ref := referrer{Subject: m.Subject.Digest, MediaType: m.MediaType, ArtifactType: m.ArtifactType, Annotations: m.Annotations}
	if ref.MediaType == "" {
		ref.MediaType = contentType
	}
	if ref.ArtifactType == "" && m.Config != nil {
		ref.ArtifactType = m.Config.MediaType
	}
	attributes, err := json.Marshal(ref)
	return attributes, m.Subject.Digest, err
}

// listReferrers answers the manifests naming rt.Ref as their subject, those of every member of a group, as an
// image index; ?artifactType= keeps those of that type. No referrer is an empty index, not a 404.
func listReferrers(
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
	manifests := []descriptor{}
	err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := referrersIn(r.Context(), svc, leaf, rt)
		for _, d := range found {
			if !slices.ContainsFunc(manifests, func(seen descriptor) bool {
				return seen.Digest == d.Digest
			}) {
				manifests = append(manifests, d)
			}
		}
		return err
	})
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if artifactType := r.URL.Query().Get("artifactType"); artifactType != "" {
		manifests = slices.DeleteFunc(manifests, func(d descriptor) bool {
			return d.ArtifactType != artifactType
		})
		w.Header().Set("OCI-Filters-Applied", "artifactType")
	}
	body, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": indexType, "manifests": manifests})
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", indexType)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// referrersIn reads the referrers a leaf holds: a hosted repository's from the attributes of its manifests, a
// proxy's from its remote, a remote without the referrers API answering none.
func referrersIn(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	rt route,
) ([]descriptor, error) {
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(ctx, leaf, rt.Image+"/referrers/"+rt.Ref)
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		var index struct {
			Manifests []descriptor `json:"manifests"`
		}
		if err := json.NewDecoder(io.LimitReader(c.Body, maxIndex)).Decode(&index); err != nil {
			return nil, fmt.Errorf("%w: the referrers of %s from %s: %w", core.ErrRemote, rt.Ref, leaf.Name, err)
		}
		return index.Manifests, nil
	}
	assets, err := svc.IndexedWith(ctx, leaf, rt.Image+"/manifests/", "subject", rt.Ref)
	if err != nil {
		return nil, err
	}
	found := make([]descriptor, 0, len(assets))
	for _, a := range assets {
		var ref referrer
		if err := json.Unmarshal(a.Attributes, &ref); err != nil {
			return nil, fmt.Errorf("referrer %s in %s: %w", a.Path, leaf.Name, err)
		}
		found = append(found, descriptor{MediaType: ref.MediaType, Digest: digestPrefix + string(a.Digest), Size: a.Size, ArtifactType: ref.ArtifactType, Annotations: ref.Annotations})
	}
	return found, nil
}

// deleteManifest deletes a manifest of a hosted repository: by digest, the manifest and every tag naming it; by
// tag, the tag alone, the manifest staying reachable by its digest.
func deleteManifest(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	rt route,
) {
	var err error
	switch hexDigest, byDigest := strings.CutPrefix(rt.Ref, digestPrefix); {
	case byDigest && validDigest(rt.Ref):
		err = svc.DeleteWithDigest(r.Context(), repo, rt.Image+"/manifests/", blob.Digest(hexDigest))
	case byDigest:
		fail(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
		return
	case validTag(rt.Ref):
		err = svc.Delete(r.Context(), repo, manifestPath(rt.Image, rt.Ref))
	default:
		fail(w, http.StatusBadRequest, "TAG_INVALID", "invalid tag")
		return
	}
	if err != nil {
		writeErr(w, r, svc, err, "MANIFEST_UNKNOWN")
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
