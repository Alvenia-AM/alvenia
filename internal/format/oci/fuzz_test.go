// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"strings"
	"testing"
)

// FuzzParseRoute checks that an accepted route has a valid image name and a reference without slash.
func FuzzParseRoute(f *testing.F) {
	for _, seed := range []string{
		"library/alpine/manifests/3.20",
		"app/blobs/sha256:" + strings.Repeat("a", 64),
		"app/blobs/uploads/",
		"a/b/tags/list",
		"/manifests/x", "App/manifests/1", "a/manifests/b/c", "",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		rt, ok := parseRoute(p)
		if !ok {
			return
		}
		if !validImage(rt.Image) || strings.Contains(rt.Ref, "/") {
			t.Errorf("parseRoute(%q) accepted %+v", p, rt)
		}
		if !strings.HasPrefix(p, rt.Image+"/"+rt.Kind) {
			t.Errorf("parseRoute(%q) = %+v, not the start of the path", p, rt)
		}
	})
}
