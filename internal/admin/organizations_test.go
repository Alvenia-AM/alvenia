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
		"bad slug":        {"Bad Slug", "Ministry", ""},
		"no name":         {"ministry", "  ", ""},
		"a name too long": {"ministry", strings.Repeat("é", MaxOrganizationName+1), ""},
		"unknown parent":  {"ministry", "Ministry", "nope"},
	} {
		if _, err := a.CreateOrganization(ctx, c[0], c[1], c[2]); !errors.Is(err, ErrInvalid) && !errors.Is(err, meta.ErrNotFound) {
			t.Errorf("%s = %v, want refused", name, err)
		}
	}
	// The limit counts characters, not bytes: 200 accented letters fit.
	parent, err := a.CreateOrganization(ctx, "ministry", strings.Repeat("é", MaxOrganizationName), "")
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

func TestAnUploadLimitIsPositiveOnAHostedRepositoryAndUnderTheCeiling(t *testing.T) {
	a, orgID := newAdmin(t)
	ctx := context.Background()
	a.storage.MaxUpload = 1 << 30
	spec := RepositorySpec{OrganizationID: orgID, Name: "limited", Format: "raw", Type: "hosted", BlobStore: "default"}
	for name, c := range map[string]struct {
		typ   string
		limit int64
	}{
		"a negative limit":         {"hosted", -1},
		"a limit on a proxy":       {"proxy", 1 << 20},
		"a limit past the ceiling": {"hosted", 2 << 30},
	} {
		s := spec
		s.Type, s.MaxUploadBytes = c.typ, c.limit
		if c.typ == "proxy" {
			s.RemoteURL = "https://example.org/"
		}
		if _, err := a.CreateRepository(ctx, s); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	spec.MaxUploadBytes = 1 << 20
	repo, err := a.CreateRepository(ctx, spec)
	if err != nil || repo.MaxUploadBytes != 1<<20 || a.UploadLimit(repo) != 1<<20 {
		t.Fatalf("a 1 MiB limit = %+v, %v", repo, err)
	}
	// Left out, the limit stays; set to zero, the format's default (1 GiB for raw) applies again.
	kept, err := a.UpdateRepository(ctx, orgID, "limited", RepositorySettings{Type: "hosted"})
	if err != nil || kept.MaxUploadBytes != 1<<20 {
		t.Errorf("an update without the limit = %+v, %v; want it kept", kept, err)
	}
	// A ceiling lowered since does not refuse other changes of a repository whose limit it now exceeds.
	a.storage.MaxUpload = 512 << 10
	if _, err := a.UpdateRepository(ctx, orgID, "limited", RepositorySettings{Type: "hosted", AnonymousRead: true}); err != nil {
		t.Errorf("an unrelated change under a lowered ceiling = %v", err)
	}
	two := int64(2 << 20)
	if _, err := a.UpdateRepository(ctx, orgID, "limited", RepositorySettings{Type: "hosted", MaxUploadBytes: &two}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a new limit past the lowered ceiling = %v, want ErrInvalid", err)
	}
	a.storage.MaxUpload = 1 << 30
	zero := int64(0)
	reset, err := a.UpdateRepository(ctx, orgID, "limited", RepositorySettings{Type: "hosted", MaxUploadBytes: &zero})
	if err != nil || reset.MaxUploadBytes != 0 || a.UploadLimit(reset) != 1<<30 {
		t.Errorf("an update to no limit = %+v, %v; want the 1 GiB default", reset, err)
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
	if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
		t.Errorf("the ministry's blob store before it shares it = %v, want ErrInvalid", err)
	}
	if _, err := a.ShareBlobStore(ctx, ministry, "shared", meta.SharingSelected, []string{"treasury"}); err != nil {
		t.Fatal(err)
	}
	repo, err := a.CreateRepository(ctx, spec)
	if err != nil || repo.Organization != "treasury" {
		t.Errorf("the ministry's blob store, shared with the treasury, used by it = %+v, %v", repo, err)
	}
	// Withdrawn, the share is accepted and names the repository it leaves in the store.
	withdrawn, err := a.ShareBlobStore(ctx, ministry, "shared", meta.SharingNone, nil)
	if err != nil || len(withdrawn.Stranded) != 1 || withdrawn.Stranded[0].QualifiedName() != "treasury/files" {
		t.Errorf("withdrawing the share = %+v, %v; want treasury/files told", withdrawn, err)
	}
	// The ministry's administrator sees who uses it, from the ministry's folder.
	if err := a.DeleteBlobStore(ctx, ministry, "shared"); !errors.Is(err, meta.ErrConflict) || !strings.Contains(err.Error(), "treasury/files") {
		t.Errorf("deleting the shared store a treasury repository uses = %v, want a conflict naming it", err)
	}
	if err := a.DeleteBlobStore(ctx, child, "shared"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("the treasury deleting the ministry's store = %v, want ErrNotFound", err)
	}
}

func TestABlobStoreIsSharedOnlyWithTheOrganizationsBelowItsOwner(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	o := defaultOrg(t, a)
	if _, err := a.CreateOrganization(ctx, "treasury", "Treasury", "default"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateOrganization(ctx, "acme", "Acme", ""); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		sharing meta.Sharing
		orgs    []string
	}{
		"an unknown sharing":           {"everyone", nil},
		"a selection naming none":      {meta.SharingSelected, nil},
		"organizations for all":        {meta.SharingAll, []string{"treasury"}},
		"an organization beside":       {meta.SharingSelected, []string{"acme"}},
		"the owner itself":             {meta.SharingSelected, []string{"default"}},
		"an organization that is none": {meta.SharingSelected, []string{"nope"}},
	} {
		if _, err := a.ShareBlobStore(ctx, o, "default", c.sharing, c.orgs); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	got, err := a.ShareBlobStore(ctx, o, "default", meta.SharingSelected, []string{"treasury", "treasury"})
	if err != nil || got.Sharing != meta.SharingSelected || !slices.Equal(got.Organizations, []string{"treasury"}) {
		t.Errorf("sharing with the treasury, named twice = %+v, %v", got, err)
	}
	if read, err := a.BlobStoreSharingOf(ctx, o, "default"); err != nil || !slices.Equal(read.Organizations, []string{"treasury"}) {
		t.Errorf("sharing read back = %+v, %v", read, err)
	}
	if _, err := a.ShareBlobStore(ctx, o, "nope", meta.SharingAll, nil); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("an unknown blob store = %v, want ErrNotFound", err)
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
