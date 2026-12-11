// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"fmt"
	"io"
	"os"
)

// Spooled is an upload held in a temporary file, for a format that reads its metadata before storing it: a
// package of gigabytes then never sits in memory. Close removes the file.
type Spooled struct {
	*os.File
	Size int64
}

// Spool copies r to a temporary file, rewound.
func Spool(
	r io.Reader,
) (*Spooled, error) {
	f, err := os.CreateTemp("", "alvenia-upload-*")
	if err != nil {
		return nil, fmt.Errorf("spool upload: %w", err)
	}
	s := &Spooled{File: f}
	if s.Size, err = io.Copy(f, r); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("copy upload: %w", err)
	}
	if err = s.Rewind(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Rewind goes back to the start of the upload, to read it again.
func (s *Spooled) Rewind() error {
	if _, err := s.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind upload: %w", err)
	}
	return nil
}

// Close closes and removes the file.
func (s *Spooled) Close() error {
	err := s.File.Close()
	if removeErr := os.Remove(s.Name()); removeErr != nil && err == nil {
		err = removeErr
	}
	return err
}
