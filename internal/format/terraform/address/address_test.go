// SPDX-License-Identifier: EUPL-1.2

package address

import (
	"strings"
	"testing"
)

func TestSplitReadsWhatJoinJoined(t *testing.T) {
	joined, ok := Join("acme", "tf", "terraform-aws__modules")
	if !ok {
		t.Fatalf("Join = %q, false", joined)
	}
	org, repo, namespace, ok := Split(joined)
	if !ok || org != "acme" || repo != "tf" || namespace != "terraform-aws__modules" {
		t.Errorf("Split(Join) = %q %q %q %t", org, repo, namespace, ok)
	}
	for _, joined := range []string{"acme", "acme__tf", "__tf__ns", "acme____ns", "acme__tf__"} {
		if _, _, _, ok := Split(joined); ok {
			t.Errorf("Split(%q) is read", joined)
		}
	}
}

func TestARepositoryWhoseNamesSplitWronglyHasNoAddressWithoutConfiguration(t *testing.T) {
	for name, c := range map[string][3]string{
		"a repository holding the separator": {"acme", "my__repo", "x"},
		"an organization holding it":         {"ac__me", "tf", "x"},
		"an organization ending with _":      {"a_", "b", "x"},
		"no repository":                      {"acme", "", "x"},
		"a dot":                              {"acme.corp", "tf", "x"},
		"past 64 characters":                 {"acme", strings.Repeat("r", 60), "x"},
	} {
		if joined, ok := Join(c[0], c[1], c[2]); ok {
			t.Errorf("%s: Join = %q, true", name, joined)
		}
	}
}
