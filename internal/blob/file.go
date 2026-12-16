// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// FileStore keeps blobs under a local or mounted directory.
type FileStore struct {
	root string
}

var _ Store = (*FileStore)(nil)

// NewFileStore uses root, creating it if needed. Uploads are spooled in root/tmp,
// on the same file system as the blobs so publishing one is an atomic rename.
func NewFileStore(
	root string,
) (*FileStore, error) {
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o750); err != nil {
		return nil, fmt.Errorf("create blob store %s: %w", root, err)
	}
	return &FileStore{root: root}, nil
}

func (s *FileStore) path(
	d Digest,
) string {
	return filepath.Join(s.root, filepath.FromSlash(key(d)))
}

func (s *FileStore) Put(
	_ context.Context,
	r io.Reader,
	accept func(Info) error,
) (Info, error) {
	f, info, err := spool(filepath.Join(s.root, "tmp"), r, accept)
	if err != nil {
		return Info{}, err
	}
	defer discard(f)
	dst := s.path(info.Digest)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return Info{}, fmt.Errorf("create blob directory: %w", err)
	}
	if err := f.Close(); err != nil {
		return Info{}, fmt.Errorf("close spool file: %w", err)
	}
	if err := os.Rename(f.Name(), dst); err != nil {
		return Info{}, fmt.Errorf("publish blob %s: %w", info.Digest, err)
	}
	return info, nil
}

func (s *FileStore) Open(
	_ context.Context,
	d Digest,
) (io.ReadCloser, error) {
	f, err := os.Open(s.path(d))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("blob %s: %w", d, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("open blob %s: %w", d, err)
	}
	return f, nil
}

func (s *FileStore) Stat(
	_ context.Context,
	d Digest,
) (Info, error) {
	fi, err := os.Stat(s.path(d))
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, fmt.Errorf("blob %s: %w", d, ErrNotFound)
	}
	if err != nil {
		return Info{}, fmt.Errorf("stat blob %s: %w", d, err)
	}
	return Info{Digest: d, Size: fi.Size()}, nil
}

func (s *FileStore) Delete(
	_ context.Context,
	d Digest,
) error {
	if err := os.Remove(s.path(d)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete blob %s: %w", d, err)
	}
	return nil
}
