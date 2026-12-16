// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestABlobStoreIsCreatedOnlyWithAValidNameAndConfiguration(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "disk"}`)}); err != nil {
		t.Fatal(err)
	}
	for name, spec := range map[string]meta.BlobStore{
		"a bad name":           {Name: "Bad Name", Type: "file", Config: []byte(`{"path": "x"}`)},
		"no path":              {Name: "nopath", Type: "file", Config: []byte(`{}`)},
		"an s3 without bucket": {Name: "nobucket", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org"}`)},
		"an unknown type":      {Name: "tape", Type: "tape", Config: []byte(`{}`)},
	} {
		if _, err := a.CreateBlobStore(ctx, o, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "other"}`)}); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("a taken name = %v, want ErrConflict", err)
	}
	// Another organization has its own names.
	acme, err := a.CreateOrganization(ctx, "acme", "Acme", "")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := a.CreateBlobStore(ctx, acme, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "disk"}`)}); err != nil || s.Organization != "acme" {
		t.Errorf("acme's disk = %+v, %v", s, err)
	}
}

func TestAFileBlobStoreStaysInTheFolderOfItsOrganization(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	root := a.BlobRoot(o)
	if _, err := a.CreateOrganization(ctx, "acme", "Acme", ""); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"elsewhere":            "/etc/alvenia",
		"out by dots":          root + "/../etc",
		"relative and out":     "a/../../etc",
		"just the parent":      "..",
		"a sibling prefix":     root + "-other/blobs",
		"another organization": filepath.Join(filepath.Dir(root), "acme", "blobs"),
		"to another, by dots":  "../acme/blobs",
		"the whole blob root":  filepath.Dir(root),
	} {
		if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "out", Type: "file", Config: []byte(`{"path": "` + path + `"}`)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "folder of default") {
			t.Errorf("%s (%s) = %v, want ErrInvalid naming the folder of default", name, path, err)
		}
	}
	// A relative path is taken from the folder, and the stored path is clean and absolute.
	s, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "inside", Type: "file", Config: []byte(`{"path": "nested/./blobs"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"path":"` + filepath.Join(root, "nested", "blobs") + `"}`; string(s.Config) != want {
		t.Errorf("stored = %s, want %s", s.Config, want)
	}
	if _, err := os.Stat(filepath.Join(root, "nested", "blobs")); err != nil {
		t.Errorf("the directory was not created in the folder: %v", err)
	}

	// The spool directory of an S3 store, where uploads are written, keeps to the same folder.
	if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "spooled", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b", "spool_dir": "/etc"}`)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "folder of default") {
		t.Errorf("an s3 spool outside the folder = %v, want ErrInvalid", err)
	}
	spooled, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "spooled", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b", "spool_dir": "nested/spool"}`)})
	if err != nil || !strings.Contains(string(spooled.Config), `"spool_dir":"`+filepath.Join(root, "nested", "spool")+`"`) {
		t.Errorf("an s3 spool inside the folder = %s, %v, want it stored absolute", spooled.Config, err)
	}
	if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "cased", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b", "Spool_Dir": "/etc"}`)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a spool key in another case = %v, want ErrInvalid", err)
	}
	empty := ""
	if s, err := a.UpdateS3BlobStore(ctx, o, "spooled", S3Settings{SpoolDir: &empty}); err != nil || strings.Contains(string(s.Config), "spool_dir") {
		t.Errorf("an emptied spool = %s, %v, want none rather than the folder", s.Config, err)
	}
	outside := "/etc"
	if _, err := a.UpdateS3BlobStore(ctx, o, "spooled", S3Settings{SpoolDir: &outside}); !errors.Is(err, ErrInvalid) {
		t.Errorf("changing the spool to outside the folder = %v, want ErrInvalid", err)
	}

	// Without a root, nothing passes, rather than everything.
	rootless := New(a.db, a.auth, a.svc, Storage{FileStores: true})
	if _, err := rootless.CreateBlobStore(ctx, o, meta.BlobStore{Name: "anywhere", Type: "file", Config: []byte(`{"path": "` + root + `/x"}`)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no blob root") {
		t.Errorf("without a root = %v, want ErrInvalid", err)
	}
}

func TestAnInstanceWithoutFileStoresTakesS3Only(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	hosted := New(a.db, a.auth, a.svc, Storage{Root: a.storage.Root})
	if _, err := hosted.CreateBlobStore(ctx, o, meta.BlobStore{Name: "disk", Type: "file", Config: []byte(`{"path": "disk"}`)}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "S3") {
		t.Errorf("a file store where none is allowed = %v, want ErrInvalid pointing to S3", err)
	}
	if _, err := hosted.CreateBlobStore(ctx, o, meta.BlobStore{Name: "bucket", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b"}`)}); err != nil {
		t.Errorf("an s3 store = %v", err)
	}
}

func TestAnS3BlobStoreChangesItsSettingsButNotWhereItsDataLives(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	if _, err := a.CreateBlobStore(ctx, o, meta.BlobStore{Name: "s3", Type: "s3", Config: []byte(`{"endpoint": "s3.example.org", "bucket": "b", "prefix": "p/", "region": "us", "access_key": "id", "secret_key": "OLD"}`)}); err != nil {
		t.Fatal(err)
	}
	stored := func() map[string]any {
		s, err := a.db.BlobStoreByName(ctx, org, "s3")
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
	if _, err := a.UpdateS3BlobStore(ctx, o, "s3", S3Settings{Region: &region, AccessKey: &key}); err != nil {
		t.Fatal(err)
	}
	got := stored()
	if got["region"] != "eu" || got["access_key"] != "id2" || got["secret_key"] != "OLD" || got["bucket"] != "b" || got["prefix"] != "p/" || got["endpoint"] != "s3.example.org" {
		t.Errorf("after update = %v, want the new region and key, the secret and the location kept", got)
	}
	secret := "NEW"
	if _, err := a.UpdateS3BlobStore(ctx, o, "s3", S3Settings{SecretKey: &secret}); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got["secret_key"] != "NEW" || got["region"] != nil {
		t.Errorf("after the second update = %v, want the new secret and the omitted region removed", got)
	}

	if _, err := a.UpdateS3BlobStore(ctx, o, "default", S3Settings{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a file store = %v, want ErrInvalid", err)
	}
	if _, err := a.UpdateS3BlobStore(ctx, o, "nope", S3Settings{}); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown = %v, want ErrNotFound", err)
	}
}

func TestABlobStoreIsDeletedOnlyOnceNothingDependsOnItAndARepositoryLeavesItsGroups(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "all", Format: "raw", Type: "group", Members: []string{"files"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, o, "default"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "used by default/files") {
		t.Errorf("a blob store a repository uses = %v, want ErrConflict naming default/files", err)
	}
	if err := a.DeleteRepository(ctx, org, "files"); err != nil {
		t.Fatalf("delete a group member = %v", err)
	}
	group, _ := a.db.RepositoryByName(ctx, org, "all")
	if members, _ := a.db.GroupMembers(ctx, group.ID); len(members) != 0 {
		t.Errorf("the group still holds %+v", members)
	}
	if err := a.DeleteRepository(ctx, org, "all"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteRepository(ctx, org, "files"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
	// No repository left, but a blob recorded: still refused, for its blobs.
	s, _ := a.db.BlobStoreByName(ctx, org, "default")
	held, _ := a.db.CreateRepository(ctx, meta.Repository{OrganizationID: org, Name: "held", Format: "raw", Type: meta.Hosted, BlobStoreID: s.ID})
	in := meta.AssetInput{Repository: held, Path: "f", Blob: blob.Info{Digest: blob.Digest(strings.Repeat("a", 64)), Size: 1}, ContentType: "x"}
	if err := a.db.ReserveBlob(ctx, s.ID, in.Blob); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.SaveAsset(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteRepository(ctx, org, "held"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, o, "default"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "still holds blobs") {
		t.Errorf("a blob store holding a blob = %v, want ErrConflict about its blobs", err)
	}
	// A negative grace purges a blob written just now.
	if _, err := a.db.PurgeOrphanBlobs(ctx, s.ID, -time.Hour, func(blob.Digest) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteBlobStore(ctx, o, "default"); err != nil {
		t.Errorf("an unused blob store = %v", err)
	}
	if err := a.DeleteBlobStore(ctx, o, "default"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
}
