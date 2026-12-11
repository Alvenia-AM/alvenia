// SPDX-License-Identifier: EUPL-1.2

package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
)

type entry struct {
	name    string
	content string
	kind    byte
}

func gzipped(
	t *testing.T,
	entries ...entry,
) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		kind := e.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.content)), Typeflag: kind}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestTopFileReadsTheFileOfTheTopFolderOnly(t *testing.T) {
	got, err := TopFile(bytes.NewReader(gzipped(t,
		entry{name: "pkg/inst/DESCRIPTION", content: "nested"},
		entry{name: "DESCRIPTION", content: "at the root"},
		entry{name: "pkg/DESCRIPTION", content: "the one"},
	)), "DESCRIPTION")
	if err != nil || string(got) != "the one" {
		t.Errorf("TopFile = %q, %v; want the top folder's file", got, err)
	}
}

func TestTarFileReadsTheFileAtItsExactPath(t *testing.T) {
	gz, err := gzip.NewReader(bytes.NewReader(gzipped(t,
		entry{name: "pkg/info/index.json", content: "nested"},
		entry{name: "./info/index.json", content: "the one"},
	)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := TarFile(gz, "./info/index.json")
	if err != nil || string(got) != "the one" {
		t.Errorf("TarFile = %q, %v; want the file at its exact path, ./ or not", got, err)
	}
}

func TestTopFileRefusesWhatHoldsNoSuchRegularFile(t *testing.T) {
	noise := make([]byte, 64<<10)
	_, _ = rand.Read(noise)
	whole := gzipped(t, entry{name: "pkg/DESCRIPTION", content: hex.EncodeToString(noise)})
	cases := map[string]struct {
		archive []byte
		want    string
	}{
		"not gzip":               {[]byte("plain"), "not a gzipped archive"},
		"missing":                {gzipped(t, entry{name: "pkg/README", content: "x"}), "no DESCRIPTION in the archive"},
		"past limit":             {gzipped(t, entry{name: "pkg/data", content: strings.Repeat("\x00", maxUnpacked)}, entry{name: "pkg/DESCRIPTION", content: "x"}), "first 64 MiB"},
		"cut in it by the limit": {gzipped(t, entry{name: "pkg/data", content: strings.Repeat("\x00", maxUnpacked-MaxFile/2)}, entry{name: "pkg/DESCRIPTION", content: strings.Repeat("x", MaxFile)}), "goes past the archive's first 64 MiB"},
		"a link":                 {gzipped(t, entry{name: "pkg/DESCRIPTION", kind: tar.TypeSymlink}), "no DESCRIPTION"},
		"too large":              {gzipped(t, entry{name: "pkg/DESCRIPTION", content: strings.Repeat("x", MaxFile+1)}), "larger than 1 MiB"},
		"cut in it":              {whole[:len(whole)/2], "read DESCRIPTION"},
		"cut header":             {whole[:20], "archive"},
		"tar garbage":            {gzipBytes(t, bytes.Repeat([]byte{0xff}, 1024)), "read archive"},
	}
	for name, c := range cases {
		if got, err := TopFile(bytes.NewReader(c.archive), "DESCRIPTION"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: TopFile = %q, %v; want an error with %q", name, got, err, c.want)
		}
	}
}

func gzipBytes(
	t *testing.T,
	raw []byte,
) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
