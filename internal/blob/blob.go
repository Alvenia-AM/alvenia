// SPDX-License-Identifier: EUPL-1.2

// Package blob stores artifact contents, addressed by their SHA-256 digest.
//
// A blob is immutable and named after the digest of its bytes, so two assets
// with the same content share one blob and a write is idempotent: storing bytes
// that are already there costs no space. The metadata layer records which asset
// points at which digest; a blob no asset references is purged by a task.
//
// Writes are atomic: the bytes are spooled and hashed first, and the blob only
// becomes visible under its digest once complete, so a reader never sees a
// truncated blob after a crash or a cancelled upload.
package blob

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// ErrNotFound is returned when no blob has the requested digest.
var ErrNotFound = errors.New("blob not found")

// Digest is the lowercase hex SHA-256 of a blob's bytes.
type Digest string

// ParseDigest validates s as a lowercase hex SHA-256.
func ParseDigest(
	s string,
) (Digest, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 || hex.EncodeToString(b) != s {
		return "", fmt.Errorf("invalid sha256 digest %q", s)
	}
	return Digest(s), nil
}

// Info describes a stored blob.
type Info struct {
	Digest Digest
	Size   int64
}

// Store is a content-addressed blob storage backend.
type Store interface {
	// Put stores everything r yields and returns its digest and size. It learns the digest before storing the
	// content under it, and stores nothing when accept, called with it, refuses.
	Put(ctx context.Context, r io.Reader, accept func(Info) error) (Info, error)
	// Open streams a blob; the caller closes the reader.
	Open(ctx context.Context, d Digest) (io.ReadCloser, error)
	// Stat returns the size of a blob, or ErrNotFound.
	Stat(ctx context.Context, d Digest) (Info, error)
	// Delete removes a blob; deleting a missing blob is not an error.
	Delete(ctx context.Context, d Digest) error
}

// key is the relative location of a blob, fanned out so no directory holds millions of entries.
func key(
	d Digest,
) string {
	return "blobs/" + string(d[0:2]) + "/" + string(d[2:4]) + "/" + string(d)
}
