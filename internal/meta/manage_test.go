// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestABlobStoreIsFoundChangedAndDeletedOnceUnused(t *testing.T) {
	db, bs := newDB(t)
	ctx := context.Background()
	got, err := db.BlobStoreByName(ctx, "default")
	if err != nil || got.ID != bs.ID {
		t.Fatalf("BlobStoreByName = %+v, %v", got, err)
	}
	if _, err := db.BlobStoreByName(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown name = %v, want ErrNotFound", err)
	}
	if err := db.UpdateBlobStoreConfig(ctx, bs.ID, []byte(`{"path": "/elsewhere"}`)); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.BlobStore(ctx, bs.ID); !strings.Contains(string(got.Config), "/elsewhere") {
		t.Errorf("config after update = %s", got.Config)
	}
	if err := db.UpdateBlobStoreConfig(ctx, 999, []byte(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("update unknown = %v, want ErrNotFound", err)
	}

	// Used by a repository, then by a blob alone: refused both times.
	repo, err := db.CreateRepository(ctx, Repository{Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteBlobStore(ctx, bs.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("delete while a repository uses it = %v, want ErrConflict", err)
	}
	if err := db.DeleteRepository(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO blobs (blob_store_id, digest, size) VALUES ($1, $2, 1)`, bs.ID, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteBlobStore(ctx, bs.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("delete while it holds a blob = %v, want ErrConflict", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM blobs WHERE blob_store_id = $1`, bs.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteBlobStore(ctx, bs.ID); err != nil {
		t.Errorf("delete unused = %v", err)
	}
	if err := db.DeleteBlobStore(ctx, bs.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
}

func TestARepositoryUpdateChangesItsSettingsOnly(t *testing.T) {
	db, bs := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{Name: "mirror", Format: "raw", Type: Proxy, BlobStoreID: bs.ID, RemoteURL: "https://example.org/", MetadataMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	repo.RemoteURL = "https://example.com/"
	repo.MetadataMaxAge = 2 * time.Minute
	repo.AnonymousRead = true
	repo.CleanupUnusedDays = 7
	if err := db.UpdateRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}
	got, err := db.RepositoryByName(ctx, "mirror")
	if err != nil {
		t.Fatal(err)
	}
	if got != repo {
		t.Errorf("after update = %+v, want %+v", got, repo)
	}
	// Zero turns the cleanup off, stored as NULL as at creation.
	repo.CleanupUnusedDays = 0
	if err := db.UpdateRepository(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.RepositoryByName(ctx, "mirror"); got.CleanupUnusedDays != 0 {
		t.Errorf("cleanup after reset = %d", got.CleanupUnusedDays)
	}
	repo.ID = 999
	if err := db.UpdateRepository(ctx, repo); !errors.Is(err, ErrNotFound) {
		t.Errorf("update unknown = %v, want ErrNotFound", err)
	}
}
