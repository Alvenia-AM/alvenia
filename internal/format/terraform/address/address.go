// SPDX-License-Identifier: EUPL-1.2

// Package address joins and splits the namespace of a Terraform address with no configuration, which carries the
// organization and the repository before the namespace itself: <organization>__<repository>__<namespace>. A
// repository whose organization or name holds the separator or a character a namespace cannot, such as a dot,
// or whose namespace would pass 64 characters, has no such address: it is reached by a host block only.
package address

import (
	"regexp"
	"strings"
)

// separator joins the three parts.
const separator = "__"

// ValidNamespace is a namespace or module name, as Terraform's registry addresses take it.
var ValidNamespace = regexp.MustCompile(`^[0-9A-Za-z](?:[0-9A-Za-z_-]{0,62}[0-9A-Za-z])?$`)

// Join is the namespace that reaches namespace of the repository repo of the organization org, false when the
// three cannot make one, or one that Split reads back as other parts.
func Join(
	org string,
	repo string,
	namespace string,
) (string, bool) {
	joined := org + separator + repo + separator + namespace
	o, r, n, ok := Split(joined)
	return joined, ok && o == org && r == repo && n == namespace && ValidNamespace.MatchString(joined)
}

// Split reads the parts Join joined, false when one is missing.
func Split(
	joined string,
) (org string, repo string, namespace string, ok bool) {
	org, rest, found := strings.Cut(joined, separator)
	if !found {
		return "", "", "", false
	}
	repo, namespace, found = strings.Cut(rest, separator)
	return org, repo, namespace, found && org != "" && repo != "" && namespace != ""
}
