// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"errors"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// errLayout rejects a path outside the Maven 2 layout, as a strict layout policy does.
var errLayout = errors.New("path does not follow the Maven 2 layout")

// checksumSuffixes are the digest files Maven publishes and verifies next to every file.
var checksumSuffixes = []string{".md5", ".sha1", ".sha256", ".sha512", ".asc"}

const metadataFile = "maven-metadata.xml"

// coordinate is what a path of the Maven 2 layout designates.
type coordinate struct {
	// Component is nil for a maven-metadata.xml, which describes several versions.
	Component *meta.ComponentKey
	Metadata  bool
	Snapshot  bool
}

// stripChecksum returns the path a checksum file is the digest of, or the path itself.
func stripChecksum(
	p string,
) string {
	for _, s := range checksumSuffixes {
		if base, ok := strings.CutSuffix(p, s); ok {
			return base
		}
	}
	return p
}

// parse reads a path of the layout <group as folders>/<artifact>/<version>/<artifact>-<version>[-<classifier>].<ext>,
// or a maven-metadata.xml at the artifact or version level.
func parse(
	p string,
) (coordinate, error) {
	segs := strings.Split(stripChecksum(p), "/")
	file := segs[len(segs)-1]
	if file == metadataFile {
		if len(segs) < 3 {
			return coordinate{}, errLayout
		}
		return coordinate{Metadata: true, Snapshot: strings.HasSuffix(segs[len(segs)-2], "-SNAPSHOT")}, nil
	}
	if len(segs) < 4 {
		return coordinate{}, errLayout
	}
	group := strings.Join(segs[:len(segs)-3], ".")
	artifact, version := segs[len(segs)-3], segs[len(segs)-2]
	snapshot := strings.HasSuffix(version, "-SNAPSHOT")
	if !strings.HasPrefix(file, artifact+"-") || !versionMatches(strings.TrimPrefix(file, artifact+"-"), version, snapshot) {
		return coordinate{}, errLayout
	}
	return coordinate{
		Component: &meta.ComponentKey{Namespace: group, Name: artifact, Version: version},
		Snapshot:  snapshot,
	}, nil
}

// versionMatches checks the part of a file name after "<artifact>-": the version, or for a
// snapshot its base version followed by a deployment timestamp, then "-<classifier>" or ".<ext>".
func versionMatches(
	rest string,
	version string,
	snapshot bool,
) bool {
	if after, ok := strings.CutPrefix(rest, version); ok {
		return strings.HasPrefix(after, ".") || strings.HasPrefix(after, "-")
	}
	if !snapshot {
		return false
	}
	base := strings.TrimSuffix(version, "SNAPSHOT")
	after, ok := strings.CutPrefix(rest, base)
	// A timestamped snapshot: yyyyMMdd.HHmmss-<build number>.
	return ok && len(after) > 16 && after[8] == '.' && after[15] == '-'
}
