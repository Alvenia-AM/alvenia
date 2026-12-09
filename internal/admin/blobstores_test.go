// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestABlobStoreIsCreatedOnlyWithAValidNameAndConfiguration(t *testing.T) {
	a := newAdmin(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := a.CreateBlobStore(ctx, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "` + dir + `/blobs"}`)}); err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]meta.BlobStore{
		"a bad name":           {Name: "Bad Name", Type: "file", Config: []byte(`{"path": "` + dir + `"}`)},
		"no path":              {Name: "nopath", Type: "file", Config: []byte(`{}`)},
		"an s3 without bucket": {Name: "nobucket", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org"}`)},
	} {
		if _, err := a.CreateBlobStore(ctx, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := a.CreateBlobStore(ctx, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "` + dir + `"}`)}); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("a taken name = %v, want ErrConflict", err)
	}
}

func TestAnS3BlobStoreChangesItsSettingsButNotWhereItsDataLives(t *testing.T) {
	a := newAdmin(t)
	ctx := context.Background()
	if _, err := a.CreateBlobStore(ctx, meta.BlobStore{Name: "s3", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b", "prefix": "p/", "region": "us", "access_key": "id", "secret_key": "OLD"}`)}); err != nil {
		t.Fatal(err)
	}
	stored := func() map[string]any {
		s, err := a.db.BlobStoreByName(ctx, "s3")
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := json.Unmarshal(s.Config, &config); err != nil {
			t.Fatal(err)
		}
		return config
	}

	region, key := "eu", "id2"
	if _, err := a.UpdateS3BlobStore(ctx, "s3", S3Settings{Region: &region, AccessKey: &key}); err != nil {
		t.Fatal(err)
	}
	got := stored()
	if got["region"] != "eu" || got["access_key"] != "id2" || got["secret_key"] != "OLD" || got["bucket"] != "b" || got["prefix"] != "p/" || got["endpoint"] != "s3.example.org" {
		t.Errorf("after update = %v, want the new region and key, the secret and the location kept", got)
	}
	secret := "NEW"
	if _, err := a.UpdateS3BlobStore(ctx, "s3", S3Settings{SecretKey: &secret}); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got["secret_key"] != "NEW" || got["region"] != nil {
		t.Errorf("after the second update = %v, want the new secret and the omitted region removed", got)
	}

	if _, err := a.UpdateS3BlobStore(ctx, "default", S3Settings{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a file store = %v, want ErrInvalid", err)
	}
	if _, err := a.UpdateS3BlobStore(ctx, "nope", S3Settings{}); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown = %v, want ErrNotFound", err)
	}
}

func TestABlobStoreOrARepositoryIsDeletedOnlyOnceNothingDependsOnIt(t *testing.T) {
	a := newAdmin(t)
	ctx := context.Background()
	if _, err := a.CreateRepository(ctx, RepositorySpec{Name: "all", Format: "raw", Type: "group", Members: []string{"files"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, "default"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "used by files") {
		t.Errorf("a blob store a repository uses = %v, want ErrConflict naming files", err)
	}
	if err := a.DeleteRepository(ctx, "files"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "member of all") {
		t.Errorf("a group member = %v, want ErrConflict naming the group all", err)
	}
	for _, name := range []string{"all", "files"} {
		if err := a.DeleteRepository(ctx, name); err != nil {
			t.Fatalf("delete %s = %v", name, err)
		}
	}
	if err := a.DeleteRepository(ctx, "files"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
	// No repository left, but a blob recorded: still refused, for its blobs.
	s, _ := a.db.BlobStoreByName(ctx, "default")
	held, _ := a.db.CreateRepository(ctx, meta.Repository{Name: "held", Format: "raw", Type: meta.Hosted, BlobStoreID: s.ID})
	if _, err := a.db.SaveAsset(ctx, meta.AssetInput{Repository: held, Path: "f", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteRepository(ctx, "held"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, "default"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "still holds blobs") {
		t.Errorf("a blob store holding a blob = %v, want ErrConflict about its blobs", err)
	}
	// A negative grace purges a blob written just now.
	if _, err := a.db.PurgeOrphanBlobs(ctx, s.ID, -time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, "default"); err != nil {
		t.Errorf("an unused blob store = %v", err)
	}
	if err := a.DeleteBlobStore(ctx, "default"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
}
