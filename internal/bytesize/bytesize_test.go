// SPDX-License-Identifier: EUPL-1.2

package bytesize

import "testing"

func TestASizeIsWrittenInItsLargestExactUnitAndReadBack(t *testing.T) {
	for n, want := range map[int64]string{500 << 20: "500MiB", 10 << 30: "10GiB", 3 << 10: "3KiB", 1536: "1536B", 1 << 40: "1TiB"} {
		got := Format(n)
		if got != want {
			t.Errorf("Format(%d) = %q, want %q", n, got, want)
		}
		if back, err := Parse(got); err != nil || back != n {
			t.Errorf("Parse(Format(%d)) = %d, %v", n, back, err)
		}
	}
}

func TestASizeIsReadInBytesOrBinaryUnits(t *testing.T) {
	for s, want := range map[string]int64{
		"1048576": 1 << 20,
		"1024KiB": 1 << 20,
		"1MiB":    1 << 20,
		" 10GiB ": 10 << 30,
		"2 TiB":   2 << 40,
		"512B":    512,
	} {
		if got, err := Parse(s); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", s, got, err, want)
		}
	}
	for _, s := range []string{"", "0", "-1MiB", "1.5GiB", "10GB", "MiB", "9999999TiB"} {
		if got, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) = %d, want refused", s, got)
		}
	}
}
