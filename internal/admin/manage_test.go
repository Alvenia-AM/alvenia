// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestARepositoryUpdateKeepsWhatItIs(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "mirror", Format: "raw", Type: "proxy", BlobStore: "default", RemoteURL: "https://example.org/"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "all", Format: "raw", Type: "group", Members: []string{"files", "mirror"}}); err != nil {
		t.Fatal(err)
	}

	thirty, tooLong := 30, MaxCleanupUnusedDays+1
	hosted, err := a.UpdateRepository(ctx, org, "files", RepositorySettings{Type: "hosted", AnonymousRead: true, CleanupUnusedDays: &thirty})
	if err != nil || !hosted.AnonymousRead || hosted.CleanupUnusedDays != 30 || hosted.BlobStoreID == 0 {
		t.Errorf("hosted = %+v, %v", hosted, err)
	}
	// Left out, the cleanup stays as it is.
	if kept, err := a.UpdateRepository(ctx, org, "files", RepositorySettings{Type: "hosted"}); err != nil || kept.CleanupUnusedDays != 30 || kept.AnonymousRead {
		t.Errorf("without a cleanup = %+v, %v, want 30 days kept", kept, err)
	}
	age := time.Minute
	proxy, err := a.UpdateRepository(ctx, org, "mirror", RepositorySettings{Type: "proxy", RemoteURL: "https://example.com/", MetadataMaxAge: &age})
	if err != nil || proxy.RemoteURL != "https://example.com/" || proxy.MetadataMaxAge != age {
		t.Errorf("proxy = %+v, %v", proxy, err)
	}
	if _, err := a.UpdateRepository(ctx, org, "all", RepositorySettings{Type: "group", AnonymousRead: true}); err != nil {
		t.Fatal(err)
	}
	group, _ := a.db.RepositoryByName(ctx, org, "all")
	if members, _ := a.db.GroupMembers(ctx, group.ID); len(members) != 2 {
		t.Errorf("group members after update = %d, want them kept", len(members))
	}

	for name, c := range map[string]struct {
		repo     string
		settings RepositorySettings
	}{
		"another type":     {"files", RepositorySettings{Type: "proxy", RemoteURL: "https://example.org/"}},
		"a remote":         {"files", RepositorySettings{Type: "hosted", RemoteURL: "https://example.org/"}},
		"a bad remote":     {"mirror", RepositorySettings{Type: "proxy", RemoteURL: "ftp://example.org/"}},
		"a long cleanup":   {"files", RepositorySettings{Type: "hosted", CleanupUnusedDays: &tooLong}},
		"a group's remote": {"all", RepositorySettings{Type: "group", RemoteURL: "https://example.org/"}},
	} {
		if _, err := a.UpdateRepository(ctx, org, c.repo, c.settings); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := a.UpdateRepository(ctx, org, "nope", RepositorySettings{Type: "hosted"}); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown = %v, want ErrNotFound", err)
	}
}

func TestUsersAreChangedReadAndDeletedByName(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	if err := a.CreateUser(ctx, "root", "root-long-password", true); err != nil {
		t.Fatal(err)
	}
	if err := a.CreateUser(ctx, "dev", "dev-long-password", false); err != nil {
		t.Fatal(err)
	}
	short := "short"
	if _, err := a.UpdateUser(ctx, auth.Principal{}, "dev", UserChange{Password: &short}); !errors.Is(err, ErrInvalid) {
		t.Errorf("short password = %v, want ErrInvalid", err)
	}
	if _, err := a.UpdateUser(ctx, auth.Principal{}, "nope", UserChange{}); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown user = %v, want ErrNotFound", err)
	}
	u, err := a.UpdateUser(ctx, auth.Principal{}, "dev", UserChange{Admin: true})
	if err != nil || !u.PlatformAdmin || u.Username != "dev" {
		t.Errorf("promote = %+v, %v", u, err)
	}
	// Both belong to the organization, so a missing permission is told apart from a missing member.
	for _, name := range []string{"dev", "root"} {
		if err := a.SetMember(ctx, org, name, meta.OrgMember); err != nil {
			t.Fatal(err)
		}
	}

	if err := a.Grant(ctx, org, "files", "dev", auth.Write); err != nil {
		t.Fatal(err)
	}
	if p, err := a.Permission(ctx, org, "files", "dev"); err != nil || p != auth.Write {
		t.Errorf("permission = %q, %v", p, err)
	}
	if perms, err := a.Permissions(ctx, org, "files"); err != nil || len(perms) != 1 || perms[0] != (auth.UserPermission{Username: "dev", Permission: auth.Write}) {
		t.Errorf("permissions = %+v, %v", perms, err)
	}
	if _, err := a.Permissions(ctx, org, "nope"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("permissions of unknown repository = %v, want ErrNotFound", err)
	}
	if _, err := a.Permission(ctx, org, "files", "root"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("no permission = %v, want ErrNotFound", err)
	}

	if err := a.DeleteUser(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteUser(ctx, "dev"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("delete again = %v, want ErrNotFound", err)
	}
	if perms, _ := a.Permissions(ctx, org, "files"); len(perms) != 0 {
		t.Errorf("permissions after deleting their holder = %+v", perms)
	}
}

func TestAnAdministratorDisablesAnotherAccountNeverTheirOwn(t *testing.T) {
	a, _ := newAdmin(t)
	ctx := context.Background()
	if err := a.CreateUser(ctx, "root", "root-long-password", true); err != nil {
		t.Fatal(err)
	}
	if err := a.CreateUser(ctx, "dev", "dev-long-password", false); err != nil {
		t.Fatal(err)
	}
	root, err := a.auth.UserByName(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	disabled := true
	if _, err := a.UpdateUser(ctx, root, "root", UserChange{Admin: true, Disabled: &disabled}); !errors.Is(err, ErrInvalid) {
		t.Errorf("disable one's own account = %v, want ErrInvalid", err)
	}
	u, err := a.UpdateUser(ctx, root, "dev", UserChange{Disabled: &disabled})
	if err != nil || !u.Disabled {
		t.Errorf("disable another account = %+v, %v", u, err)
	}
	if read, err := a.auth.UserByName(ctx, "dev"); err != nil || !read.Disabled {
		t.Errorf("account read after it is disabled = %+v, %v", read, err)
	}
}
