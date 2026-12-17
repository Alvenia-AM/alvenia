// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"slices"
	"strconv"
	"strings"
)

// versionItem is a part of a version as Maven's ComparableVersion splits it: a number, a qualifier, or the
// list of the parts after a dash.
//
// A version splits at dots and dashes and where digits meet letters; a dash or such a transition opens a
// sublist. Trailing zeros, empty qualifiers and their aliases (ga, final, release) are dropped, so 1, 1.0 and
// 1-ga are equal. Numbers compare by value, qualifiers by the order alpha < beta < milestone < rc (cr) <
// snapshot < release < sp < any other, the others alphabetically; a number is above a qualifier or a list, and
// a list above a qualifier, so 1-1 is above 1-sp and 1.1 above 1-1.
type versionItem struct {
	kind  int
	value string
	items []*versionItem
}

const (
	intItem = iota
	stringItem
	listItem
)

// qualifiers are the known qualifiers in their order; the empty one is a release.
var qualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

var qualifierAliases = map[string]string{"ga": "", "final": "", "release": "", "cr": "rc"}

// rank orders qualifiers as text: the known ones by their place, any other after them, alphabetically.
func rank(
	q string,
) string {
	if i := slices.Index(qualifiers, q); i >= 0 {
		return strconv.Itoa(i)
	}
	return strconv.Itoa(len(qualifiers)) + "-" + q
}

func newItem(
	s string,
	digits bool,
	followedByDigit bool,
) *versionItem {
	if digits {
		return &versionItem{kind: intItem, value: strings.TrimLeft(s, "0")}
	}
	if full, ok := map[string]string{"a": "alpha", "b": "beta", "m": "milestone"}[s]; ok && followedByDigit {
		s = full
	}
	if alias, ok := qualifierAliases[s]; ok {
		s = alias
	}
	return &versionItem{kind: stringItem, value: s}
}

func parseVersion(
	version string,
) *versionItem {
	version = strings.ToLower(version)
	root := &versionItem{kind: listItem}
	list, stack := root, []*versionItem{root}
	sublist := func() {
		child := &versionItem{kind: listItem}
		list.items = append(list.items, child)
		list = child
		stack = append(stack, child)
	}
	digits, start := false, 0
	for i := 0; i < len(version); i++ {
		c := version[i]
		switch {
		case c == '.' || c == '-':
			if i == start {
				list.items = append(list.items, &versionItem{kind: intItem})
			} else {
				list.items = append(list.items, newItem(version[start:i], digits, false))
			}
			start = i + 1
			if c == '-' {
				sublist()
			}
		case c >= '0' && c <= '9':
			if !digits && i > start {
				// A qualifier after a dot weighs as after a dash: 1.0.0.X1 < 1.0.0-X2.
				if len(list.items) > 0 {
					sublist()
				}
				list.items = append(list.items, newItem(version[start:i], false, true))
				start = i
				sublist()
			}
			digits = true
		default:
			if digits && i > start {
				list.items = append(list.items, newItem(version[start:i], true, false))
				start = i
				sublist()
			}
			digits = false
		}
	}
	if len(version) > start {
		if !digits && len(list.items) > 0 {
			sublist()
		}
		list.items = append(list.items, newItem(version[start:], digits, false))
	}
	for i := len(stack) - 1; i >= 0; i-- {
		stack[i].normalize()
	}
	return root
}

// normalize drops the trailing parts that weigh nothing, up to the last number or qualifier.
func (v *versionItem) normalize() {
	for i := len(v.items) - 1; i >= 0; i-- {
		if v.items[i].isNull() {
			v.items = slices.Delete(v.items, i, i+1)
		} else if v.items[i].kind != listItem {
			break
		}
	}
}

func (v *versionItem) isNull() bool {
	if v.kind == listItem {
		return len(v.items) == 0
	}
	return v.value == ""
}

// compare orders v and o, a nil o being a missing part.
func (v *versionItem) compare(
	o *versionItem,
) int {
	if o == nil {
		switch {
		case v.kind == stringItem:
			return strings.Compare(rank(v.value), rank(""))
		case v.kind == listItem:
			for _, item := range v.items {
				if c := item.compare(nil); c != 0 {
					return c
				}
			}
			return 0
		case v.isNull():
			return 0
		default:
			return 1
		}
	}
	if v.kind != o.kind {
		order := map[int]int{stringItem: 0, listItem: 1, intItem: 2}
		return order[v.kind] - order[o.kind]
	}
	switch v.kind {
	case intItem:
		if len(v.value) != len(o.value) {
			return len(v.value) - len(o.value)
		}
		return strings.Compare(v.value, o.value)
	case stringItem:
		return strings.Compare(rank(v.value), rank(o.value))
	}
	for i := range max(len(v.items), len(o.items)) {
		var c int
		switch {
		case i >= len(v.items):
			c = -o.items[i].compare(nil)
		case i >= len(o.items):
			c = v.items[i].compare(nil)
		default:
			c = v.items[i].compare(o.items[i])
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// compareVersions orders two Maven versions as Maven does, negative when a is lower.
func compareVersions(
	a string,
	b string,
) int {
	return parseVersion(a).compare(parseVersion(b))
}
