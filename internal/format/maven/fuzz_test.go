// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"strings"
	"testing"
)

// FuzzParse checks that a parsed path names its version folder and file consistently.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"org/example/lib/1.0/lib-1.0.jar",
		"org/example/lib/1.0-SNAPSHOT/lib-1.0-20260101.120000-1.jar",
		"org/example/lib/maven-metadata.xml",
		"org/example/lib/1.0/lib-1.0.jar.sha1",
		"lib-1.0.jar", "", "/", "a/b/c/d",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		c, err := parse(p)
		if err != nil || c.Component == nil {
			return
		}
		segs := strings.Split(stripChecksum(p), "/")
		if c.Component.Version != segs[len(segs)-2] || c.Component.Name != segs[len(segs)-3] {
			t.Errorf("parse(%q) = %+v, not the folders of the path", p, c.Component)
		}
		if !strings.HasPrefix(segs[len(segs)-1], c.Component.Name+"-") {
			t.Errorf("parse(%q) accepted a file not named after its artifact", p)
		}
	})
}
