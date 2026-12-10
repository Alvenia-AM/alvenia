// SPDX-License-Identifier: EUPL-1.2

// Package bytesize reads a size written for people, such as 500MiB, the way a setting or a form gives it.
package bytesize

import (
	"errors"
	"strconv"
	"strings"
)

// units are the binary units a size may end with, from the largest.
var units = []struct {
	suffix string
	shift  uint
}{
	{"TiB", 40},
	{"GiB", 30},
	{"MiB", 20},
	{"KiB", 10},
	{"B", 0},
}

// Format writes n in the largest binary unit that divides it exactly, the form Parse reads back: 500MiB, 1536B.
func Format(
	n int64,
) string {
	for _, u := range units {
		if n > 0 && n%(1<<u.shift) == 0 {
			return strconv.FormatInt(n>>u.shift, 10) + u.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}

// Parse reads a positive whole number of bytes, written bare or with a binary unit: 1048576, 1024KiB, 1MiB.
func Parse(
	s string,
) (int64, error) {
	s = strings.TrimSpace(s)
	number, shift := s, uint(0)
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			number, shift = strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), u.shift
			break
		}
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n <= 0 || n > (1<<63-1)>>shift {
		return 0, errors.New("want a positive size such as 512MiB, 10GiB or a number of bytes")
	}
	return n << shift, nil
}
