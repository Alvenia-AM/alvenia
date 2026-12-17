// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
)

func TestPermissionsAreReadAndGoWithTheirUser(t *testing.T) {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := meta.New(pool, keys)
	org, err := db.OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := db.CreateBlobStore(ctx, meta.BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "/data"}`)})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := db.CreateRepository(ctx, meta.Repository{OrganizationID: org.ID, Name: "files", Format: "raw", Type: meta.Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	s := New(pool, keys)
	ops, err := s.CreateUser(ctx, "ops", "ops-long-password", false)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := s.CreateUser(ctx, "dev", "dev-long-password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(ctx, ops, repo.ID, Write); err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(ctx, dev, repo.ID, Read); err != nil {
		t.Fatal(err)
	}

	perms, err := s.Permissions(ctx, repo.ID)
	want := []UserPermission{{Username: "dev", Permission: Read}, {Username: "ops", Permission: Write}}
	if err != nil || len(perms) != 2 || perms[0] != want[0] || perms[1] != want[1] {
		t.Errorf("Permissions = %+v, %v, want %+v", perms, err, want)
	}
	if p, err := s.Permission(ctx, ops, repo.ID); err != nil || p != Write {
		t.Errorf("Permission of ops = %q, %v", p, err)
	}

	if err := s.DeleteUser(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Permission(ctx, dev, repo.ID); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("permission of a deleted user = %v, want ErrNotFound", err)
	}
	if err := s.DeleteUser(ctx, dev); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
	if err := s.UpdateUser(ctx, dev, true, nil, nil); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("update a deleted user = %v, want ErrNotFound", err)
	}
}

// While one transaction removes an administrator, removing the other must wait for it, then see it gone and refuse.
func TestRemovingTheLastTwoAdministratorsAtOnceLeavesOne(t *testing.T) {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	s := New(pool, keys)
	a, err := s.CreateUser(ctx, "a", "a-long-password", true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateUser(ctx, "b", "b-long-password", true)
	if err != nil {
		t.Fatal(err)
	}

	first, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if err := keepAnAdministrator(ctx, first, a); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(ctx, `UPDATE users SET platform_admin = false WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}

	second := make(chan error, 1)
	go func() { second <- s.UpdateUser(ctx, b, false, nil, nil) }()
	select {
	case err := <-second:
		t.Fatalf("the second removal did not wait for the first: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; !errors.Is(err, meta.ErrConflict) {
		t.Errorf("second removal = %v, want ErrConflict: b is the last administrator", err)
	}
}
