// SPDX-License-Identifier: EUPL-1.2

package conda

import (
	"archive/zip"
	"compress/bzip2"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/archive"
)

const (
	// indexPath is where a package keeps its metadata, in its info tarball.
	indexPath = "info/index.json"
	// maxZstdWindow bounds the memory a zstd frame may ask of the decoder.
	maxZstdWindow = 64 << 20
)

// readIndex reads the info/index.json of a package: a bzip2 tar for .tar.bz2, a zip holding a zstd
// info-*.tar.zst for .conda.
func readIndex(
	pkg *core.Spooled,
	file string,
) (packageIndex, error) {
	var raw []byte
	var err error
	if strings.HasSuffix(file, tarBz2) {
		raw, err = archive.TarFile(bzip2.NewReader(pkg), indexPath)
	} else {
		raw, err = condaIndex(pkg, pkg.Size)
	}
	if err != nil {
		return packageIndex{}, err
	}
	var index packageIndex
	if err := json.Unmarshal(raw, &index); err != nil {
		return packageIndex{}, fmt.Errorf("read the info/index.json: %w", err)
	}
	index.raw = raw
	return index, nil
}

// condaIndex reads the info/index.json of a .conda package from its info-*.tar.zst.
func condaIndex(
	pkg io.ReaderAt,
	size int64,
) ([]byte, error) {
	zr, err := zip.NewReader(pkg, size)
	if err != nil {
		return nil, fmt.Errorf("not a .conda package: %w", err)
	}
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "info-") && strings.HasSuffix(f.Name, ".tar.zst") {
			return infoIndex(f)
		}
	}
	return nil, errors.New("no info-*.tar.zst in the .conda package")
}

// infoIndex reads info/index.json from the zstd tar f, the decompressed size bounded by archive.TarFile.
func infoIndex(
	f *zip.File,
) ([]byte, error) {
	member, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", f.Name, err)
	}
	defer func() {
		_ = member.Close()
	}()
	// One decoder goroutine: only the head of the tar is read.
	zs, err := zstd.NewReader(member, zstd.WithDecoderMaxMemory(maxZstdWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	defer zs.Close()
	return archive.TarFile(zs, indexPath)
}
