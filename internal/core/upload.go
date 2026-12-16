// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// StartUpload opens an upload to path in a hosted repository, received in chunks over several requests that
// any instance may serve, and returns the token naming it.
func (s *Service) StartUpload(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (string, error) {
	if repo.Type != meta.Hosted {
		return "", fmt.Errorf("write to %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return s.db.CreateUploadSession(ctx, repo.ID, path)
}

// UploadSize returns the size the upload token names has reached, or ErrNotFound when it is not an upload to
// path in repo.
func (s *Service) UploadSize(
	ctx context.Context,
	repo meta.Repository,
	path string,
	token string,
) (int64, error) {
	session, err := s.uploadSession(ctx, repo, path, token)
	return session.Size, err
}

// AppendUpload stores r as the next chunk of an upload and returns the upload's new size; a chunk taking it past
// the repository's limit is refused with ErrTooLarge, before it is stored.
func (s *Service) AppendUpload(
	ctx context.Context,
	repo meta.Repository,
	path string,
	token string,
	r io.Reader,
) (int64, error) {
	session, err := s.uploadSession(ctx, repo, path, token)
	if err != nil {
		return 0, err
	}
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return 0, err
	}
	limit := s.UploadLimit(repo)
	// Capped so that reading one byte past the room left never overflows, whatever the limit.
	room := min(limit-session.Size, math.MaxInt64-1)
	info, err := st.Put(ctx, io.LimitReader(r, room+1), func(info blob.Info) error {
		if info.Size > room {
			return fmt.Errorf("upload to %s past %d bytes: %w", path, limit, ErrTooLarge)
		}
		return s.db.ReserveBlob(ctx, repo.BlobStoreID, info)
	})
	if err != nil {
		return 0, err
	}
	size, err := s.db.AddUploadChunk(ctx, session.ID, repo.BlobStoreID, info, limit)
	switch {
	case errors.Is(err, meta.ErrTooLarge):
		return 0, fmt.Errorf("upload to %s past %d bytes: %w", path, limit, ErrTooLarge)
	case errors.Is(err, meta.ErrNotFound):
		return 0, fmt.Errorf("upload %s: %w", token, ErrNotFound)
	}
	return size, err
}

// FinishUpload stores the chunks of an upload, in order, as the asset u describes, and ends the upload whatever
// the outcome: content not matching u.Digest is refused with ErrDigestMismatch.
func (s *Service) FinishUpload(
	ctx context.Context,
	repo meta.Repository,
	path string,
	token string,
	u Upload,
) (meta.Asset, error) {
	session, err := s.uploadSession(ctx, repo, path, token)
	if err != nil {
		return meta.Asset{}, err
	}
	defer func() {
		if err := s.db.DeleteUploadSession(context.WithoutCancel(ctx), session.ID); err != nil {
			s.logger.Warn("upload not ended: the worker expires it", "upload", token, "error", err)
		}
	}()
	chunks, err := s.db.UploadChunks(ctx, session.ID)
	if err != nil {
		return meta.Asset{}, err
	}
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return meta.Asset{}, err
	}
	content := &chunkReader{ctx: ctx, store: st, chunks: chunks}
	defer func() {
		_ = content.Close()
	}()
	return s.Store(ctx, repo, u, content)
}

// CancelUpload ends an upload without storing it.
func (s *Service) CancelUpload(
	ctx context.Context,
	repo meta.Repository,
	path string,
	token string,
) error {
	session, err := s.uploadSession(ctx, repo, path, token)
	if err != nil {
		return err
	}
	return s.db.DeleteUploadSession(ctx, session.ID)
}

func (s *Service) uploadSession(
	ctx context.Context,
	repo meta.Repository,
	path string,
	token string,
) (meta.UploadSession, error) {
	session, err := s.db.UploadSessionOf(ctx, repo.ID, path, token)
	if errors.Is(err, meta.ErrNotFound) {
		return meta.UploadSession{}, fmt.Errorf("upload %s: %w", token, ErrNotFound)
	}
	return session, err
}

// chunkReader reads the chunks of an upload one after the other, opening each only once the previous is read.
type chunkReader struct {
	ctx     context.Context
	store   blob.Store
	chunks  []blob.Digest
	current io.ReadCloser
}

func (c *chunkReader) Read(
	p []byte,
) (int, error) {
	for {
		if c.current == nil {
			if len(c.chunks) == 0 {
				return 0, io.EOF
			}
			rc, err := c.store.Open(c.ctx, c.chunks[0])
			if err != nil {
				return 0, fmt.Errorf("read upload chunk %s: %w", c.chunks[0], err)
			}
			c.current, c.chunks = rc, c.chunks[1:]
		}
		n, err := c.current.Read(p)
		if errors.Is(err, io.EOF) {
			err = c.current.Close()
			c.current = nil
		}
		if n > 0 || err != nil {
			return n, err
		}
	}
}

func (c *chunkReader) Close() error {
	if c.current == nil {
		return nil
	}
	return c.current.Close()
}
