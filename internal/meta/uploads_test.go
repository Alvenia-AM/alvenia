// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// uploadTo starts an upload to path in a new hosted repository of the blob store.
func uploadTo(
	t *testing.T,
	db *DB,
	bs BlobStore,
	org int64,
	name string,
) (Repository, UploadSession) {
	t.Helper()
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: name, Format: "docker", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateUploadSession(ctx, repo.ID, "img")
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.UploadSessionOf(ctx, repo.ID, "img", token)
	if err != nil {
		t.Fatal(err)
	}
	return repo, session
}

// chunk appends to an upload a blob reserved as an upload reserves it.
func chunk(
	t *testing.T,
	db *DB,
	session UploadSession,
	store int64,
	d blob.Digest,
	size int64,
) (int64, error) {
	t.Helper()
	ctx := context.Background()
	if err := db.ReserveBlob(ctx, store, blob.Info{Digest: d, Size: size}); err != nil {
		t.Fatal(err)
	}
	return db.AddUploadChunk(ctx, session.ID, store, blob.Info{Digest: d, Size: size}, 10)
}

func TestThePurgeSparesTheChunksOfAnOpenUploadUntilItEnds(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, session := uploadTo(t, db, bs, org, "h")
	if size, err := chunk(t, db, session, bs.ID, digest("a"), 3); err != nil || size != 3 {
		t.Fatalf("AddUploadChunk = %d, %v", size, err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if got := purged(t, db, bs.ID); len(got) != 0 {
		t.Errorf("purge during the upload deleted %v", got)
	}
	if chunks, err := db.UploadChunks(ctx, session.ID); err != nil || !slices.Equal(chunks, []blob.Digest{digest("a")}) {
		t.Errorf("UploadChunks = %v, %v", chunks, err)
	}
	if err := db.DeleteUploadSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UploadSessionOf(ctx, repo.ID, "img", session.Token); !errors.Is(err, ErrNotFound) {
		t.Errorf("an ended upload = %v, want ErrNotFound", err)
	}
	if got := purged(t, db, bs.ID); !slices.Equal(got, []blob.Digest{digest("a")}) {
		t.Errorf("purge once the upload ended = %v, want its chunk", got)
	}
}

func TestAChunkIsRefusedPastTheLimitOnAnEndedUploadOrOnceItsBlobIsPurged(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	_, session := uploadTo(t, db, bs, org, "h")
	if _, err := chunk(t, db, session, bs.ID, digest("a"), 8); err != nil {
		t.Fatal(err)
	}
	if _, err := chunk(t, db, session, bs.ID, digest("b"), 3); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a chunk past the limit = %v, want ErrTooLarge", err)
	}
	aged(t, db, bs.ID, digest("c"))
	purged(t, db, bs.ID)
	if _, err := db.AddUploadChunk(ctx, session.ID, bs.ID, blob.Info{Digest: digest("c"), Size: 1}, 10); !errors.Is(err, ErrBlobPurged) {
		t.Errorf("a chunk purged since its reservation = %v, want ErrBlobPurged", err)
	}
	if err := db.DeleteUploadSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := chunk(t, db, session, bs.ID, digest("d"), 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("a chunk of an ended upload = %v, want ErrNotFound", err)
	}
}

func TestAnUploadIdleTooLongExpiresAndARecentOneStays(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	idleRepo, idle := uploadTo(t, db, bs, org, "idle")
	recentRepo, recent := uploadTo(t, db, bs, org, "recent")
	if _, err := db.pool.Exec(ctx, `UPDATE upload_sessions SET updated_at = now() - interval '8 days' WHERE id = $1`, idle.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ExpireUploadSessions(ctx, 7*24*time.Hour); err != nil || n != 1 {
		t.Errorf("ExpireUploadSessions = %d, %v, want the idle upload", n, err)
	}
	if _, err := db.UploadSessionOf(ctx, idleRepo.ID, "img", idle.Token); !errors.Is(err, ErrNotFound) {
		t.Errorf("the idle upload = %v, want ErrNotFound", err)
	}
	if _, err := db.UploadSessionOf(ctx, recentRepo.ID, "img", recent.Token); err != nil {
		t.Errorf("the recent upload = %v, want it kept", err)
	}
}
