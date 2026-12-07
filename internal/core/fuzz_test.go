// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"strings"
	"testing"
)

// FuzzCleanPath checks that an accepted path is returned unchanged and can never leave its repository.
func FuzzCleanPath(f *testing.F) {
	for _, seed := range []string{"a/b.jar", "", "/a", "a/", "a//b", "a/../b", "./a", "..", "a/./b"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		clean, err := CleanPath(p)
		if err != nil {
			return
		}
		if clean != p {
			t.Errorf("CleanPath(%q) = %q, want it unchanged", p, clean)
		}
		if strings.HasPrefix(clean, "/") || strings.HasSuffix(clean, "/") {
			t.Errorf("CleanPath accepted %q with a slash at an end", p)
		}
		for seg := range strings.SplitSeq(clean, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Errorf("CleanPath accepted %q with segment %q", p, seg)
			}
		}
	})
}
