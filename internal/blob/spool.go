// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

// spool copies r into a new temporary file of dir while hashing it, and leaves the file rewound once accept
// took its digest. The caller owns the file and removes it.
func spool(
	dir string,
	r io.Reader,
	accept func(Info) error,
) (*os.File, Info, error) {
	f, err := os.CreateTemp(dir, "upload-*")
	if err != nil {
		return nil, Info{}, fmt.Errorf("create spool file: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		discard(f)
		return nil, Info{}, fmt.Errorf("spool upload: %w", err)
	}
	info := Info{Digest: Digest(hex.EncodeToString(h.Sum(nil))), Size: n}
	if err := accept(info); err != nil {
		discard(f)
		return nil, Info{}, err
	}
	return f, info, nil
}

// discard closes and removes a spool file; both errors are moot once the upload is abandoned or stored.
func discard(
	f *os.File,
) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}
