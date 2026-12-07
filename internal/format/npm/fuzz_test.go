// SPDX-License-Identifier: EUPL-1.2

package npm

import (
	"strings"
	"testing"
)

// FuzzParseRequest checks that an accepted path names a valid package and, at most, one tarball under it.
func FuzzParseRequest(f *testing.F) {
	for _, seed := range []string{"lodash", "@scope/pkg", "@scope/pkg/-/pkg-1.0.0.tgz", "lodash/-/lodash-4.17.21.tgz", "@scope", "a/b/c", "", "@/x"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		req, ok := parseRequest(p)
		if !ok {
			return
		}
		if !validName(req.Package) {
			t.Errorf("parseRequest(%q) accepted the invalid package %q", p, req.Package)
		}
		if strings.Contains(req.Tarball, "/") || (req.Tarball != "" && !strings.HasSuffix(req.Tarball, ".tgz")) {
			t.Errorf("parseRequest(%q) accepted the tarball %q", p, req.Tarball)
		}
		want := req.Package
		if req.Tarball != "" {
			want += "/-/" + req.Tarball
		}
		if want != p {
			t.Errorf("parseRequest(%q) = %+v, which does not rebuild the path", p, req)
		}
	})
}
