// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxMetadata bounds a maven-metadata.xml read from a member; the largest stay far under 1 MiB.
const maxMetadata = 4 << 20

// metadata is a maven-metadata.xml of any level: the plugins of a group, the versions of an artifact, or the
// files of a snapshot version.
type metadata struct {
	XMLName      xml.Name    `xml:"metadata"`
	ModelVersion string      `xml:"modelVersion,attr,omitempty"`
	GroupID      string      `xml:"groupId,omitempty"`
	ArtifactID   string      `xml:"artifactId,omitempty"`
	Version      string      `xml:"version,omitempty"`
	Versioning   *versioning `xml:"versioning"`
	Plugins      []plugin    `xml:"plugins>plugin"`
}

type versioning struct {
	Latest           string            `xml:"latest,omitempty"`
	Release          string            `xml:"release,omitempty"`
	Snapshot         *snapshot         `xml:"snapshot"`
	Versions         []string          `xml:"versions>version"`
	LastUpdated      string            `xml:"lastUpdated,omitempty"`
	SnapshotVersions []snapshotVersion `xml:"snapshotVersions>snapshotVersion"`
}

type snapshot struct {
	Timestamp   string `xml:"timestamp,omitempty"`
	BuildNumber int    `xml:"buildNumber,omitempty"`
	LocalCopy   bool   `xml:"localCopy,omitempty"`
}

type snapshotVersion struct {
	Classifier string `xml:"classifier,omitempty"`
	Extension  string `xml:"extension,omitempty"`
	Value      string `xml:"value"`
	Updated    string `xml:"updated,omitempty"`
}

type plugin struct {
	Name       string `xml:"name,omitempty"`
	Prefix     string `xml:"prefix"`
	ArtifactID string `xml:"artifactId"`
}

// merge adds what o says to m: every plugin prefix and version, the highest latest and release, the newest
// snapshot with its files and the last update; m wins what both say otherwise.
func (m *metadata) merge(
	o metadata,
) {
	for _, p := range o.Plugins {
		if !slices.ContainsFunc(m.Plugins, func(q plugin) bool { return q.Prefix == p.Prefix }) {
			m.Plugins = append(m.Plugins, p)
		}
	}
	if o.Versioning == nil {
		return
	}
	if m.Versioning == nil {
		m.Versioning = o.Versioning
		return
	}
	v, ov := m.Versioning, o.Versioning
	for _, version := range ov.Versions {
		if !slices.Contains(v.Versions, version) {
			v.Versions = append(v.Versions, version)
		}
	}
	v.Release = highest(v.Release, ov.Release)
	// Maven writes no latest when it deploys a release, so a member's release may top the others' latest.
	if v.Latest = highest(v.Latest, ov.Latest); v.Latest != "" {
		v.Latest = highest(v.Latest, v.Release)
	}
	if newer(ov.Snapshot, v.Snapshot) {
		v.Snapshot, v.SnapshotVersions = ov.Snapshot, ov.SnapshotVersions
	}
	v.LastUpdated = max(v.LastUpdated, ov.LastUpdated)
}

// highest is the higher of two versions, either being empty when a member names none.
func highest(
	a string,
	b string,
) string {
	if a == "" || (b != "" && compareVersions(b, a) > 0) {
		return b
	}
	return a
}

// newer reports whether snapshot a was deployed after b: its timestamp, yyyyMMdd.HHmmss, then its build number.
func newer(
	a *snapshot,
	b *snapshot,
) bool {
	switch {
	case a == nil:
		return false
	case b == nil || a.Timestamp != b.Timestamp:
		return b == nil || a.Timestamp > b.Timestamp
	default:
		return a.BuildNumber > b.BuildNumber
	}
}

// checksums are the digests Maven fetches next to a file; a merged file has no signature to serve.
var checksums = map[string]func() hash.Hash{".md5": md5.New, ".sha1": sha1.New, ".sha256": sha256.New, ".sha512": sha512.New}

// serveMetadata answers a maven-metadata.xml of a group, or one of its checksums: the files of the same path in
// each repository the group stands for, merged, and the digests of the merged file.
func serveMetadata(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	file := stripChecksum(p)
	sum, isChecksum := checksums[strings.TrimPrefix(p, file)]
	if p != file && !isChecksum {
		svc.WriteError(w, r, fmt.Errorf("%s of a merged file in %s: %w", p, repo.Name, core.ErrNotFound))
		return
	}
	body, err := mergedMetadata(r, repo, svc, file)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	contentType := "application/xml"
	if isChecksum {
		h := sum()
		_, _ = h.Write(body)
		body, contentType = []byte(hex.EncodeToString(h.Sum(nil))), "text/plain"
	}
	digest := sha256.Sum256(body)
	svc.ServeContent(w, r, core.Content{
		Asset: meta.Asset{Path: p, ContentType: contentType, Digest: blob.Digest(hex.EncodeToString(digest[:])), Size: int64(len(body))},
		Body:  memoryBody{bytes.NewReader(body)},
	})
}

// memoryBody serves a computed file as a stored one is served, its ETag, ranges and conditions included.
type memoryBody struct {
	*bytes.Reader
}

func (memoryBody) Close() error {
	return nil
}

// mergedMetadata reads file in each repository repo stands for and merges them, versions in Maven's order.
func mergedMetadata(
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	file string,
) ([]byte, error) {
	var merged *metadata
	err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		c, err := svc.Get(r.Context(), leaf, file)
		if err != nil {
			return err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		var m metadata
		if err := xml.NewDecoder(io.LimitReader(c.Body, maxMetadata)).Decode(&m); err != nil {
			return fmt.Errorf("%s in %s: %w", file, leaf.Name, err)
		}
		if merged == nil {
			merged = &m
		} else {
			merged.merge(m)
		}
		return nil
	})
	if err == nil && merged == nil {
		err = fmt.Errorf("%s in %s: %w", file, repo.Name, core.ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	if merged.Versioning != nil {
		slices.SortStableFunc(merged.Versioning.Versions, compareVersions)
	}
	out, err := xml.MarshalIndent(merged, "", "  ")
	if err != nil {
		return nil, err
	}
	return bytes.Join([][]byte{[]byte(xml.Header), out, []byte("\n")}, nil), nil
}
