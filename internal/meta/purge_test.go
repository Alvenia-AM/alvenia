// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// aged records d in store as an upload reserves it, then ages it past the purge's hour of grace.
func aged(
	t *testing.T,
	db *DB,
	store int64,
	d blob.Digest,
) {
	t.Helper()
	ctx := context.Background()
	if err := db.ReserveBlob(ctx, store, blob.Info{Digest: d, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '2 hours' WHERE digest = $1`, d); err != nil {
		t.Fatal(err)
	}
}

// purged runs the purge with an hour of grace and returns the blobs whose content it deleted.
func purged(
	t *testing.T,
	db *DB,
	store int64,
) []blob.Digest {
	t.Helper()
	var deleted []blob.Digest
	n, err := db.PurgeOrphanBlobs(context.Background(), store, time.Hour, func(d blob.Digest) error {
		deleted = append(deleted, d)
		return nil
	})
	if err != nil || n != len(deleted) {
		t.Fatalf("PurgeOrphanBlobs = %d, %v, after deleting %v", n, err, deleted)
	}
	return deleted
}

func recorded(
	t *testing.T,
	db *DB,
	store int64,
	d blob.Digest,
) bool {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM blobs WHERE blob_store_id = $1 AND digest = $2`, store, d).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func TestAPurgeSkipsTheBlobAnUploadHoldsUntilTheNextPass(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	held := digest("a")
	aged(t, db, bs.ID, held)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, lockBlob, bs.ID, held); err != nil {
		t.Fatal(err)
	}
	if got := purged(t, db, bs.ID); len(got) != 0 {
		t.Errorf("purge while an upload holds the blob deleted %v", got)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := purged(t, db, bs.ID); !slices.Equal(got, []blob.Digest{held}) || recorded(t, db, bs.ID, held) {
		t.Errorf("purge once released = %v, want the blob deleted and forgotten", got)
	}
}

func TestAnUploadOfTheContentThePurgeDeletesWaitsThenRecordsItAgain(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	d := digest("b")
	aged(t, db, bs.ID, d)
	reserved := make(chan error, 1)
	n, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, func(blob.Digest) error {
		go func() {
			reserved <- db.ReserveBlob(ctx, bs.ID, blob.Info{Digest: d, Size: 1})
		}()
		select {
		case err := <-reserved:
			return fmt.Errorf("the upload reserved the blob while its content was being deleted: %v", err)
		case <-time.After(300 * time.Millisecond):
			return nil
		}
	})
	if err != nil || n != 1 {
		t.Fatalf("PurgeOrphanBlobs = %d, %v", n, err)
	}
	if err := <-reserved; err != nil {
		t.Fatal(err)
	}
	if !recorded(t, db, bs.ID, d) {
		t.Fatal("the upload's reservation was lost")
	}
	if got := purged(t, db, bs.ID); len(got) != 0 {
		t.Errorf("a blob reserved just now was purged: %v", got)
	}
}

func TestAnAssetWhoseBlobWasPurgedSinceItsReservationIsRefused(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	d := digest("c")
	// An upload whose content took longer to store than the purge's grace.
	aged(t, db, bs.ID, d)
	if got := purged(t, db, bs.ID); !slices.Equal(got, []blob.Digest{d}) {
		t.Fatalf("purge = %v, want the aged reservation", got)
	}
	_, err = db.SaveAsset(ctx, AssetInput{Repository: repo, Path: "f", Blob: blob.Info{Digest: d, Size: 1}, ContentType: "x"})
	if !errors.Is(err, ErrBlobPurged) {
		t.Fatalf("SaveAsset = %v, want ErrBlobPurged", err)
	}
	if _, err := db.Asset(ctx, repo.ID, "f"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Asset = %v, want the refused asset unrecorded", err)
	}
	if !recorded(t, db, bs.ID, d) {
		t.Error("the blob is not recorded again, so its content could never be reclaimed")
	}
}

func TestAFailedDeletionKeepsItsBlobForTheNextPass(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	aged(t, db, bs.ID, digest("d"))
	aged(t, db, bs.ID, digest("e"))
	failure := errors.New("store unreachable")
	n, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, func(blob.Digest) error {
		return failure
	})
	if !errors.Is(err, failure) || n != 0 {
		t.Fatalf("PurgeOrphanBlobs = %d, %v, want the store's failure", n, err)
	}
	if !recorded(t, db, bs.ID, digest("d")) || !recorded(t, db, bs.ID, digest("e")) {
		t.Fatal("a blob whose content was not deleted was forgotten")
	}
	if got := purged(t, db, bs.ID); len(got) != 2 {
		t.Errorf("next pass = %v, want both blobs", got)
	}
}

func TestThePurgeGoesThroughMoreOrphansThanOneBatch(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO blobs (blob_store_id, digest, size, written_at)
		SELECT $1, lpad(to_hex(g), 64, '0'), 1, now() - interval '2 hours' FROM generate_series(1, $2) g`, bs.ID, purgeBatch+1); err != nil {
		t.Fatal(err)
	}
	got := purged(t, db, bs.ID)
	slices.Sort(got)
	if len(got) != purgeBatch+1 || len(slices.Compact(got)) != purgeBatch+1 {
		t.Errorf("purge deleted %d distinct blobs, want %d", len(got), purgeBatch+1)
	}
}

func TestAnUploadThatCannotLockItsBlobRecordsNothing(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	d := digest("f")
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()
	if _, err := tx.Exec(ctx, lockBlob, bs.ID, d); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if err := db.ReserveBlob(short, bs.ID, blob.Info{Digest: d, Size: 1}); err == nil {
		t.Error("ReserveBlob recorded a blob whose lock another upload holds")
	}
	short, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := db.SaveAsset(short, AssetInput{Repository: repo, Path: "f", Blob: blob.Info{Digest: d, Size: 1}, ContentType: "x"}); err == nil {
		t.Error("SaveAsset recorded an asset whose blob's lock another upload holds")
	}
	if recorded(t, db, bs.ID, d) {
		t.Error("the blob was recorded without its lock")
	}
}

func TestAPurgeCutOffFromTheDatabaseKeepsItsBlobForTheNextPass(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.PurgeOrphanBlobs(cancelled, bs.ID, time.Hour, func(blob.Digest) error { return nil }); err == nil {
		t.Error("a purge without a database reported no failure")
	}
	// A digest of its own, for the lock found below to be this purge's only, whatever other tests run.
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	d := blob.Digest(hex.EncodeToString(random[:]))
	aged(t, db, bs.ID, d)
	// The purge's connection is cut once the content is deleted, before the blob is forgotten.
	_, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, func(blob.Digest) error {
		_, err := db.pool.Exec(ctx, `SELECT pg_terminate_backend(l.pid) FROM pg_locks l
			WHERE l.locktype = 'advisory' AND l.classid = $3 AND l.objid = hashtext($1::text || '/' || $2::text)::oid`, bs.ID, d, blobLockClass)
		return err
	})
	if err == nil {
		t.Fatal("a purge cut off from its database reported no failure")
	}
	if !recorded(t, db, bs.ID, d) {
		t.Fatal("the blob was forgotten without its purge completing")
	}
	if got := purged(t, db, bs.ID); !slices.Equal(got, []blob.Digest{d}) {
		t.Errorf("next pass = %v, want the blob forgotten", got)
	}
}
