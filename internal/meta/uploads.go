// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// UploadSession is an upload received in chunks: Token names it to the client, Size counts its chunks.
type UploadSession struct {
	ID    int64
	Token string
	Size  int64
}

// CreateUploadSession starts an upload to path in a repository, and returns the token naming it.
func (db *DB) CreateUploadSession(
	ctx context.Context,
	repositoryID int64,
	path string,
) (string, error) {
	var token string
	err := db.pool.QueryRow(ctx, `INSERT INTO upload_sessions (repository_id, path) VALUES ($1, $2) RETURNING token`,
		repositoryID, path).Scan(&token)
	if err != nil {
		return "", fmt.Errorf("start upload to %s: %w", path, err)
	}
	return token, nil
}

// UploadSessionOf returns the upload token names, if it goes to path in the repository, else ErrNotFound.
func (db *DB) UploadSessionOf(
	ctx context.Context,
	repositoryID int64,
	path string,
	token string,
) (UploadSession, error) {
	var s UploadSession
	err := db.pool.QueryRow(ctx, `SELECT s.id, s.token, coalesce(sum(c.size), 0)::bigint
		FROM upload_sessions s LEFT JOIN upload_chunks c ON c.session_id = s.id
		WHERE s.token = $1 AND s.repository_id = $2 AND s.path = $3 GROUP BY s.id`, token, repositoryID, path).Scan(&s.ID, &s.Token, &s.Size)
	if errors.Is(err, pgx.ErrNoRows) {
		return UploadSession{}, fmt.Errorf("upload %s: %w", token, ErrNotFound)
	}
	if err != nil {
		return UploadSession{}, fmt.Errorf("read upload %s: %w", token, err)
	}
	return s, nil
}

// AddUploadChunk appends a blob ReserveBlob recorded to an upload, and returns the upload's new size. A chunk
// taking the upload past limit is refused with ErrTooLarge, a session gone with ErrNotFound, and a blob the
// purge removed since its reservation with ErrBlobPurged.
func (db *DB) AddUploadChunk(
	ctx context.Context,
	sessionID int64,
	storeID int64,
	info blob.Info,
	limit int64,
) (int64, error) {
	var size int64
	purged := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Locked first, so the chunks of one upload sent at once take their positions one after the other.
		tag, err := tx.Exec(ctx, `UPDATE upload_sessions SET updated_at = now() WHERE id = $1`, sessionID)
		if err != nil {
			return fmt.Errorf("lock upload: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("upload %d: %w", sessionID, ErrNotFound)
		}
		var position int
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(size), 0)::bigint FROM upload_chunks WHERE session_id = $1`,
			sessionID).Scan(&position, &size); err != nil {
			return fmt.Errorf("read upload chunks: %w", err)
		}
		if info.Size > limit-size {
			return fmt.Errorf("upload past %d bytes: %w", limit, ErrTooLarge)
		}
		if purged, err = holdBlob(ctx, tx, storeID, info); err != nil || purged {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO upload_chunks (session_id, position, blob_store_id, digest, size) VALUES ($1, $2, $3, $4, $5)`,
			sessionID, position, storeID, info.Digest, info.Size); err != nil {
			return fmt.Errorf("record upload chunk: %w", err)
		}
		size += info.Size
		return nil
	})
	if err == nil && purged {
		err = ErrBlobPurged
	}
	if err != nil {
		return 0, err
	}
	return size, nil
}

// UploadChunks returns the blobs of an upload's chunks, in order.
func (db *DB) UploadChunks(
	ctx context.Context,
	sessionID int64,
) ([]blob.Digest, error) {
	rows, err := db.pool.Query(ctx, `SELECT digest FROM upload_chunks WHERE session_id = $1 ORDER BY position`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("read upload chunks: %w", err)
	}
	chunks, err := pgx.CollectRows(rows, pgx.RowTo[blob.Digest])
	if err != nil {
		return nil, fmt.Errorf("read upload chunks: %w", err)
	}
	return chunks, nil
}

// DeleteUploadSession ends an upload; its chunks' blobs are left to the orphan purge.
func (db *DB) DeleteUploadSession(
	ctx context.Context,
	sessionID int64,
) error {
	if _, err := db.pool.Exec(ctx, `DELETE FROM upload_sessions WHERE id = $1`, sessionID); err != nil {
		return fmt.Errorf("end upload %d: %w", sessionID, err)
	}
	return nil
}

// ExpireUploadSessions ends the uploads that received nothing for idle, and returns how many.
func (db *DB) ExpireUploadSessions(
	ctx context.Context,
	idle time.Duration,
) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM upload_sessions WHERE updated_at < now() - make_interval(secs => $1)`, idle.Seconds())
	if err != nil {
		return 0, fmt.Errorf("expire uploads: %w", err)
	}
	return tag.RowsAffected(), nil
}
