// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
)

func TestABlobStoreIsFoundChangedAndDeletedOnceUnused(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	got, err := db.BlobStoreByName(ctx, org, "default")
	if err != nil || got.ID != bs.ID || got.Organization != DefaultOrganization {
		t.Fatalf("BlobStoreByName = %+v, %v", got, err)
	}
	if _, err := db.BlobStoreByName(ctx, org, "nope"); !errors.Is(err, ErrNotFound) {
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
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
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
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "mirror", Format: "raw", Type: Proxy, BlobStoreID: bs.ID, RemoteURL: "https://example.org/", MetadataMaxAge: time.Hour})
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
	got, err := db.RepositoryByName(ctx, org, "mirror")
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
	if got, _ := db.RepositoryByName(ctx, org, "mirror"); got.CleanupUnusedDays != 0 {
		t.Errorf("cleanup after reset = %d", got.CleanupUnusedDays)
	}
	repo.ID = 999
	if err := db.UpdateRepository(ctx, repo); !errors.Is(err, ErrNotFound) {
		t.Errorf("update unknown = %v, want ErrNotFound", err)
	}
}

func TestUsageCountsAssetsByRepositoryAndBlobsOnceByStore(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	other, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: org, Name: "other", Type: "file", Config: []byte(`{"path": "/other"}`)})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "a", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	b, _ := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "b", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	empty, _ := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "empty", Format: "raw", Type: Hosted, BlobStoreID: other.ID})
	// The same blob behind two assets of a and one of b: three assets, one blob.
	for _, in := range []AssetInput{
		{Repository: a, Path: "x", Blob: blob.Info{Digest: digest("a"), Size: 10}, ContentType: "x"},
		{Repository: a, Path: "y", Blob: blob.Info{Digest: digest("a"), Size: 10}, ContentType: "x"},
		{Repository: a, Path: "z", Blob: blob.Info{Digest: digest("b"), Size: 5}, ContentType: "x"},
		{Repository: b, Path: "x", Blob: blob.Info{Digest: digest("a"), Size: 10}, ContentType: "x"},
	} {
		if _, err := db.SaveAsset(ctx, in); err != nil {
			t.Fatal(err)
		}
	}

	repos, err := db.RepositoryUsage(ctx, []int64{a.ID, b.ID, empty.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := repos[a.ID]; got != (Usage{Count: 3, Bytes: 25}) {
		t.Errorf("a = %+v, want 3 assets of 25 bytes", got)
	}
	if got := repos[b.ID]; got != (Usage{Count: 1, Bytes: 10}) {
		t.Errorf("b = %+v, want 1 asset of 10 bytes", got)
	}
	if _, ok := repos[empty.ID]; ok {
		t.Error("an empty repository is listed")
	}
	if only, _ := db.RepositoryUsage(ctx, []int64{b.ID}); len(only) != 1 {
		t.Errorf("usage of b alone = %+v, want b only", only)
	}

	stores, err := db.BlobStoreUsage(ctx, []int64{bs.ID, other.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := stores[bs.ID]; got != (Usage{Count: 2, Bytes: 15}) {
		t.Errorf("default = %+v, want 2 distinct blobs of 15 bytes", got)
	}
	if _, ok := stores[other.ID]; ok {
		t.Error("an empty blob store is listed")
	}
}
