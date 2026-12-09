// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestAnOrganizationIsCreatedWithAValidSlugANameAndAKnownParent(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	for name, c := range map[string][3]string{
		"bad slug":       {"Bad Slug", "Ministry", ""},
		"no name":        {"ministry", "  ", ""},
		"unknown parent": {"ministry", "Ministry", "nope"},
	} {
		if _, err := a.CreateOrganization(ctx, c[0], c[1], c[2]); !errors.Is(err, ErrInvalid) && !errors.Is(err, meta.ErrNotFound) {
			t.Errorf("%s = %v, want refused", name, err)
		}
	}
	parent, err := a.CreateOrganization(ctx, "ministry", "Ministry", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.CreateOrganization(ctx, "treasury", "Treasury", "ministry")
	if err != nil || child.ParentID != parent.ID {
		t.Errorf("treasury = %+v, %v; want it below the ministry", child, err)
	}
	if _, err := a.CreateOrganization(ctx, "treasury", "Again", ""); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("a taken slug = %v, want ErrConflict", err)
	}
	if err := a.DeleteOrganization(ctx, "ministry"); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("deleting an organization with one below = %v, want ErrConflict", err)
	}
}

func TestARepositoryStoresInABlobStoreOfItsOrganizationOrAbove(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	ministry, err := a.CreateOrganization(ctx, "ministry", "Ministry", "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.CreateOrganization(ctx, "treasury", "Treasury", "ministry")
	if err != nil {
		t.Fatal(err)
	}
	spec := RepositorySpec{OrganizationID: child.ID, Name: "files", Format: "raw", Type: "hosted", BlobStore: "shared"}
	if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
		t.Errorf("a blob store nobody above has = %v, want ErrInvalid", err)
	}
	// The default organization's blob store serves neither of them.
	spec.BlobStore = "default"
	if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
		t.Errorf("another organization's blob store = %v, want ErrInvalid", err)
	}
	if _, err := a.CreateBlobStore(ctx, ministry, meta.BlobStore{Name: "shared", Type: "file", Config: []byte(`{"path": "shared"}`)}); err != nil {
		t.Fatal(err)
	}
	spec.BlobStore = "shared"
	repo, err := a.CreateRepository(ctx, spec)
	if err != nil || repo.Organization != "treasury" {
		t.Errorf("the ministry's blob store, used by the treasury = %+v, %v", repo, err)
	}
	// The ministry's administrator sees who uses it, from the ministry's folder.
	if err := a.DeleteBlobStore(ctx, ministry, "shared"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "treasury/files") {
		t.Errorf("deleting the shared store a treasury repository uses = %v, want a conflict naming it", err)
	}
	if err := a.DeleteBlobStore(ctx, child, "shared"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("the treasury deleting the ministry's store = %v, want ErrNotFound", err)
	}
}

func TestAGroupGathersRepositoriesOfItsOwnOrganizationOnly(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	other, err := a.CreateOrganization(ctx, "acme", "Acme", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateBlobStore(ctx, other, meta.BlobStore{Name: "default", Type: "file", Config: []byte(`{"path": "default"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: other.ID, Name: "secret", Format: "raw", Type: "hosted", BlobStore: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "all", Format: "raw", Type: "group", Members: []string{"secret"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a group of default gathering acme's secret = %v, want ErrInvalid", err)
	}
	if got, _ := a.Candidates(ctx, meta.Repository{OrganizationID: org, Format: "raw"}); slices.Contains(got, "secret") {
		t.Errorf("candidates in default = %v, offering acme's secret", got)
	}
}

func TestAMemberHasAKnownRoleAndLeavesWithTheirPermissions(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	if err := a.CreateUser(ctx, "dev", "long-enough-password", false); err != nil {
		t.Fatal(err)
	}
	if err := a.SetMember(ctx, org, "dev", "owner"); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown role = %v, want ErrInvalid", err)
	}
	if err := a.SetMember(ctx, org, "nobody", meta.OrgMember); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("an unknown user = %v, want ErrNotFound", err)
	}
	if err := a.SetMember(ctx, org, "dev", meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	if err := a.Grant(ctx, org, "files", "dev", "write"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetMember(ctx, org, "dev", meta.OrgAdmin); err != nil {
		t.Fatal(err)
	}
	if members, _ := a.Members(ctx, org); len(members) != 1 || members[0].Role != meta.OrgAdmin {
		t.Errorf("members = %+v, want dev an administrator", members)
	}
	if err := a.RemoveMember(ctx, org, "dev"); err != nil {
		t.Fatal(err)
	}
	if perms, _ := a.Permissions(ctx, org, "files"); len(perms) != 0 {
		t.Errorf("permissions once dev left = %+v", perms)
	}
	if err := a.RemoveMember(ctx, org, "dev"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("removing again = %v, want ErrNotFound", err)
	}
}
