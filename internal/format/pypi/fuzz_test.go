// SPDX-License-Identifier: EUPL-1.2

package pypi

import "testing"

// FuzzNormalize checks that normalizing twice changes nothing, so a canonical project URL never redirects again.
func FuzzNormalize(f *testing.F) {
	for _, seed := range []string{"Django", "zope.interface", "my__pkg--name", "A-._-B", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		once := normalize(name)
		if twice := normalize(once); twice != once {
			t.Errorf("normalize(%q) = %q, then %q", name, once, twice)
		}
		if validProject.MatchString(name) && !validProject.MatchString(once) {
			t.Errorf("normalize turned the valid project %q into the invalid %q", name, once)
		}
	})
}
