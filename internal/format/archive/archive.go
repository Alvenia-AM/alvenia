// SPDX-License-Identifier: EUPL-1.2

// Package archive reads the one file a format needs from a package archive, such as a Helm chart's Chart.yaml
// or an R package's DESCRIPTION, bounded so an archive built to exhaust the server is refused.
package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// maxUnpacked bounds what is decompressed while looking for the file: packaging tools write it first, so a
	// larger read is an archive built to burn CPU.
	maxUnpacked = 64 << 20
	// MaxFile bounds the file read.
	MaxFile = 1 << 20
)

// ErrMissing means an archive holds no file of the name looked for, as opposed to one it cannot read.
var ErrMissing = errors.New("missing file")

// TopFile returns the regular file name at the top folder of a gzipped tar, <folder>/<name>.
func TopFile(
	gzipped io.Reader,
	name string,
) ([]byte, error) {
	gz, err := gzip.NewReader(gzipped)
	if err != nil {
		return nil, fmt.Errorf("not a gzipped archive: %w", err)
	}
	return find(gz, name, func(entry string) bool {
		top, rest, _ := strings.Cut(entry, "/")
		return top != "" && top != "." && rest == name
	})
}

// TarFile returns the regular file at path in a tar read from r, already decompressed; an entry and path may
// both start with ./, as tar writes it.
func TarFile(
	r io.Reader,
	path string,
) ([]byte, error) {
	want := strings.TrimPrefix(path, "./")
	return find(r, want, func(entry string) bool {
		return strings.TrimPrefix(entry, "./") == want
	})
}

// ZipFile returns the first file of a zip whose name matches, name naming it in errors; a file larger than
// MaxFile is refused.
func ZipFile(
	data io.ReaderAt,
	size int64,
	name string,
	match func(string) bool,
) ([]byte, error) {
	zr, err := zip.NewReader(data, size)
	if err != nil {
		return nil, fmt.Errorf("not a zip archive: %w", err)
	}
	for _, f := range zr.File {
		if !match(f.Name) || f.FileInfo().IsDir() {
			continue
		}
		return zipEntry(f, name)
	}
	return nil, fmt.Errorf("%w: no %s in the archive", ErrMissing, name)
}

// ZipFiles returns the files of a zip whose names match, by name; a file larger than MaxFile is refused, and
// more than maxFiles of them too.
func ZipFiles(
	data io.ReaderAt,
	size int64,
	match func(string) bool,
	maxFiles int,
) (map[string][]byte, error) {
	zr, err := zip.NewReader(data, size)
	if err != nil {
		return nil, fmt.Errorf("not a zip archive: %w", err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		if !match(f.Name) || f.FileInfo().IsDir() {
			continue
		}
		if len(files) == maxFiles {
			return nil, fmt.Errorf("more than %d files of the kind looked for in the archive", maxFiles)
		}
		if files[f.Name], err = zipEntry(f, f.Name); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// zipEntry reads an entry of at most MaxFile, whatever size its header claims: MaxFile+1 bytes at most are
// decompressed.
func zipEntry(
	f *zip.File,
	name string,
) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	defer func() {
		_ = r.Close()
	}()
	return readBounded(r, name)
}

// readBounded reads the file name from r, refusing one larger than MaxFile: MaxFile+1 bytes at most are read.
func readBounded(
	r io.Reader,
	name string,
) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxFile+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if len(raw) > MaxFile {
		return nil, fmt.Errorf("the %s is larger than %d MiB", name, MaxFile>>20)
	}
	return raw, nil
}

// find returns the first regular file of the tar in r whose entry name matches, name naming it in errors.
func find(
	r io.Reader,
	name string,
	match func(string) bool,
) ([]byte, error) {
	unpacked := &io.LimitedReader{R: r, N: maxUnpacked}
	// The limit cuts the archive anywhere, an entry's middle included.
	cut := func() bool {
		return unpacked.N <= 0
	}
	tr := tar.NewReader(unpacked)
	for {
		h, err := tr.Next()
		switch {
		case err != nil && cut():
			return nil, fmt.Errorf("no %s in the archive's first %d MiB", name, maxUnpacked>>20)
		case errors.Is(err, io.EOF):
			return nil, fmt.Errorf("%w: no %s in the archive", ErrMissing, name)
		case err != nil:
			return nil, fmt.Errorf("read archive: %w", err)
		}
		if !match(h.Name) || h.Typeflag != tar.TypeReg {
			continue
		}
		raw, err := readBounded(tr, name)
		if err != nil && cut() {
			return nil, fmt.Errorf("the %s goes past the archive's first %d MiB", name, maxUnpacked>>20)
		}
		return raw, err
	}
}

// Gzip compresses data the same way every time: no name nor time in its header, so an index listing the digest
// of the compressed file stays true.
func Gzip(
	data []byte,
) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write(data); err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	if err := z.Close(); err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	return b.Bytes(), nil
}
