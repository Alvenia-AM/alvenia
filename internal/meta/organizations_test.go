// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alvenia-am/alvenia/internal/meta/metatest"
)

// tree creates parent > child, and sibling beside parent, under no organization.
func tree(
	t *testing.T,
	db *DB,
) (parent, child, sibling Organization) {
	t.Helper()
	ctx := context.Background()
	var err error
	if parent, err = db.CreateOrganization(ctx, Organization{Slug: "ministry", Name: "Ministry"}); err != nil {
		t.Fatal(err)
	}
	if child, err = db.CreateOrganization(ctx, Organization{Slug: "treasury", Name: "Treasury", ParentID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	if sibling, err = db.CreateOrganization(ctx, Organization{Slug: "acme", Name: "Acme"}); err != nil {
		t.Fatal(err)
	}
	return parent, child, sibling
}

func TestARepositoryNameIsUniqueInItsOrganizationOnly(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	_, _, other := tree(t, db)
	for _, o := range []int64{org, other.ID} {
		if _, err := db.CreateRepository(ctx, Repository{OrganizationID: o, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID}); err != nil {
			t.Fatalf("files in organization %d: %v", o, err)
		}
	}
	if _, err := db.CreateRepository(ctx, Repository{OrganizationID: other.ID, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second files in acme = %v, want a conflict", err)
	}
	got, err := db.RepositoryByName(ctx, other.ID, "files")
	if err != nil || got.OrganizationID != other.ID || got.Organization != "acme" {
		t.Errorf("files of acme = %+v, %v", got, err)
	}
	if names, _ := db.RepositoriesIn(ctx, bs.ID); !slices.Equal(names, []string{"acme/files", "default/files"}) {
		t.Errorf("repositories in the blob store = %v, want both, named with their organization", names)
	}
}

func TestABlobStoreGrantedAboveServesBelowButNotBeside(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	parent, child, sibling := tree(t, db)
	if err := db.GrantBlobStore(ctx, bs.ID, parent.ID); err != nil {
		t.Fatal(err)
	}
	for org, want := range map[Organization]int{parent: 1, child: 1, sibling: 0} {
		stores, err := db.UsableBlobStores(ctx, org.ID)
		if err != nil || len(stores) != want {
			t.Errorf("stores usable by %s = %v, %v; want %d", org.Slug, stores, err, want)
		}
	}
	if err := db.RevokeBlobStore(ctx, bs.ID, parent.ID); err != nil {
		t.Fatal(err)
	}
	if stores, _ := db.UsableBlobStores(ctx, child.ID); len(stores) != 0 {
		t.Errorf("stores usable by treasury once revoked = %v", stores)
	}
	if err := db.RevokeBlobStore(ctx, bs.ID, parent.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoking again = %v, want not found", err)
	}
}

func TestAnOrganizationWithChildrenOrRepositoriesIsNotDeleted(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	parent, child, _ := tree(t, db)
	if err := db.DeleteOrganization(ctx, parent.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("deleting ministry with treasury below = %v, want a conflict", err)
	}
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: child.ID, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteOrganization(ctx, child.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("deleting treasury with a repository = %v, want a conflict", err)
	}
	if err := db.DeleteRepository(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	for _, o := range []Organization{child, parent} {
		if err := db.DeleteOrganization(ctx, o.ID); err != nil {
			t.Errorf("deleting %s once empty: %v", o.Slug, err)
		}
	}
}

func TestIsAncestorFollowsTheTreeUpOnly(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	parent, child, sibling := tree(t, db)
	for _, c := range []struct {
		ancestor, org Organization
		want          bool
	}{
		{parent, child, true},
		{parent, parent, true},
		{child, parent, false},
		{sibling, child, false},
	} {
		if got, err := db.IsAncestor(ctx, c.ancestor.ID, c.org.ID); err != nil || got != c.want {
			t.Errorf("IsAncestor(%s, %s) = %v, %v; want %v", c.ancestor.Slug, c.org.Slug, got, err, c.want)
		}
	}
}

func TestLeavingAnOrganizationDropsItsPermissionsAndTokensOnly(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	_, _, other := tree(t, db)
	var userID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO users (username, password_hash) VALUES ('ann', 'x') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	for i, o := range []int64{org, other.ID} {
		if err := db.SetMembership(ctx, userID, o, OrgMember); err != nil {
			t.Fatal(err)
		}
		repo, err := db.CreateRepository(ctx, Repository{OrganizationID: o, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO repository_permissions (user_id, repository_id, permission) VALUES ($1, $2, 'read')`, userID, repo.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO tokens (user_id, name, token_hash, organization_id) VALUES ($1, $2, $3, $4)`,
			userID, "ci-"+strconv.Itoa(i), strings.Repeat(strconv.Itoa(i), 64), o); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RemoveMembership(ctx, userID, other.ID); err != nil {
		t.Fatal(err)
	}
	var permissions, tokens int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM repository_permissions WHERE user_id = $1),
		(SELECT count(*) FROM tokens WHERE user_id = $1)`, userID).Scan(&permissions, &tokens); err != nil {
		t.Fatal(err)
	}
	if permissions != 1 || tokens != 1 {
		t.Errorf("after leaving acme: %d permissions and %d tokens, want those of default only", permissions, tokens)
	}
	if members, _ := db.Members(ctx, org); len(members) != 1 || members[0].Username != "ann" || members[0].Role != OrgMember {
		t.Errorf("members of default = %+v", members)
	}
	if err := db.RemoveMembership(ctx, userID, other.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("leaving acme again = %v, want not found", err)
	}
}

// TestTheMigrationMovesAnInstanceIntoTheDefaultOrganization runs the migrations up to 0005, fills the schema as
// an instance had it, then applies the organization migration.
func TestTheMigrationMovesAnInstanceIntoTheDefaultOrganization(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	before := fstest.MapFS{}
	err := fs.WalkDir(migrationFiles, "migrations", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Compare(d.Name(), "0006") >= 0 {
			return err
		}
		data, err := fs.ReadFile(migrationFiles, path)
		before[path] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate(ctx, pool, before); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO users (username, password_hash, admin) VALUES ('root', 'x', true), ('dev', 'x', false)`,
		`INSERT INTO blob_stores (name, type, config) VALUES ('default', 'file', '{}')`,
		`INSERT INTO repositories (name, format, type, blob_store_id) VALUES ('files', 'raw', 'hosted', 1)`,
		`INSERT INTO tokens (user_id, name, token_hash, kind) VALUES (2, 'ci', repeat('a', 64), 'token'),
			(2, 'session-0123456789ab', repeat('b', 64), 'session')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if _, err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	db := New(pool)
	org, err := db.OrganizationBySlug(ctx, DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	members, err := db.Members(ctx, org.ID)
	if err != nil || !slices.Equal(members, []Member{{UserID: 2, Username: "dev", Role: OrgMember}, {UserID: 1, Username: "root", Role: OrgAdmin}}) {
		t.Errorf("members of default = %+v, %v; want root its administrator and dev a member", members, err)
	}
	if repo, err := db.RepositoryByName(ctx, org.ID, "files"); err != nil || repo.Organization != DefaultOrganization {
		t.Errorf("files = %+v, %v; want it in default", repo, err)
	}
	if stores, err := db.UsableBlobStores(ctx, org.ID); err != nil || len(stores) != 1 {
		t.Errorf("stores usable by default = %v, %v; want the existing one", stores, err)
	}
	var scoped, sessions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE organization_id = $1), count(*) FILTER (WHERE organization_id IS NULL AND kind = 'session') FROM tokens`,
		org.ID).Scan(&scoped, &sessions); err != nil {
		t.Fatal(err)
	}
	if scoped != 1 || sessions != 1 {
		t.Errorf("%d tokens reach default and %d sessions reach none, want 1 and 1", scoped, sessions)
	}
}
