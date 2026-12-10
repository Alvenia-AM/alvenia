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
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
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
	in, err := db.RepositoriesIn(ctx, bs.ID)
	if err != nil || len(in) != 2 || in[0].QualifiedName() != "acme/files" || in[1].QualifiedName() != "default/files" {
		t.Errorf("repositories in the blob store = %+v, %v; want acme/files then default/files", in, err)
	}
	if none, _ := db.RepositoriesIn(ctx, bs.ID+1); len(none) != 0 {
		t.Errorf("repositories of another blob store = %+v, want none", none)
	}
	// A repository called aaa in default still comes after acme's: the organization sorts first.
	aaa, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "aaa", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	acmeFiles, _ := db.RepositoryByName(ctx, other.ID, "files")
	repos, err := db.RepositoriesByID(ctx, []int64{aaa.ID, acmeFiles.ID})
	if err != nil || len(repos) != 2 || repos[0].QualifiedName() != "acme/files" || repos[1].QualifiedName() != "default/aaa" {
		t.Errorf("RepositoriesByID = %+v, %v; want acme/files then default/aaa", repos, err)
	}
}

func TestABlobStoreServesItsOrganizationAndBelowTheNearestFirst(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	parent, child, sibling := tree(t, db)
	store := func(o Organization, name string) BlobStore {
		t.Helper()
		s, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: o.ID, Name: name, Type: "file", Config: []byte(`{"path": "/` + o.Slug + `/` + name + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	shared, parentDisk := store(parent, "shared"), store(parent, "disk")
	childDisk := store(child, "disk")
	if _, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: parent.ID, Name: "disk", Type: "file", Config: []byte(`{}`)}); !errors.Is(err, ErrConflict) {
		t.Errorf("a second disk in the ministry = %v, want a conflict", err)
	}
	usable := func(o Organization) []int64 {
		t.Helper()
		stores, err := db.UsableBlobStores(ctx, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, s := range stores {
			ids = append(ids, s.ID)
		}
		return ids
	}
	// Not shared yet: the ministry's stores serve the ministry alone.
	if got := usable(child); !slices.Equal(got, []int64{childDisk.ID}) {
		t.Errorf("stores usable by the treasury before any share = %v, want its own disk %d", got, childDisk.ID)
	}
	for _, s := range []BlobStore{shared, parentDisk} {
		if err := db.SetBlobStoreSharing(ctx, s.ID, SharingAll, nil); err != nil {
			t.Fatal(err)
		}
	}
	// By name: the treasury's own disk hides the ministry's, and the ministry's shared serves it.
	if got := usable(child); !slices.Equal(got, []int64{childDisk.ID, shared.ID}) {
		t.Errorf("stores usable by the treasury = %v, want its disk %d then the shared %d", got, childDisk.ID, shared.ID)
	}
	if got := usable(parent); !slices.Equal(got, []int64{parentDisk.ID, shared.ID}) {
		t.Errorf("stores usable by the ministry = %v, want its own, none of the treasury's", got)
	}
	if got := usable(sibling); len(got) != 0 {
		t.Errorf("stores usable by acme = %v, want none", got)
	}
	if got, err := db.BlobStoreByName(ctx, child.ID, "shared"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the ministry's shared read as the treasury's own = %+v, %v; want not found", got, err)
	}
	if err := db.DeleteOrganization(ctx, sibling.ID); err != nil {
		t.Errorf("deleting acme, which has no blob store = %v", err)
	}
	if err := db.DeleteOrganization(ctx, child.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("deleting the treasury with its blob store = %v, want a conflict", err)
	}
}

func TestASelectedShareServesTheChosenOrganizationsAndThoseBelowThemOnly(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	parent, child, _ := tree(t, db)
	other, err := db.CreateOrganization(ctx, Organization{Slug: "customs", Name: "Customs", ParentID: parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	payroll, err := db.CreateOrganization(ctx, Organization{Slug: "payroll", Name: "Payroll", ParentID: child.ID})
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: parent.ID, Name: "shared", Type: "file", Config: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetBlobStoreSharing(ctx, store.ID, SharingSelected, []int64{child.ID}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetBlobStoreSharing(ctx, store.ID+1000, SharingAll, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("sharing a blob store that is none = %v, want ErrNotFound", err)
	}
	for org, want := range map[Organization]bool{parent: true, child: true, payroll: true, other: false} {
		stores, err := db.UsableBlobStores(ctx, org.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(stores) == 1; got != want {
			t.Errorf("%s may use the shared store: %v, want %v", org.Slug, got, want)
		}
	}
	if slugs, _ := db.BlobStoreShares(ctx, store.ID); !slices.Equal(slugs, []string{"treasury"}) {
		t.Errorf("shares = %v, want treasury", slugs)
	}

	// Withdrawn, the share leaves payroll's repository working, and told.
	if _, err := db.CreateRepository(ctx, Repository{OrganizationID: payroll.ID, Name: "files", Format: "raw", Type: Hosted, BlobStoreID: store.ID}); err != nil {
		t.Fatal(err)
	}
	if stranded, _ := db.StrandedRepositories(ctx, store.ID); len(stranded) != 0 {
		t.Errorf("stranded while shared = %v, want none", stranded)
	}
	if err := db.SetBlobStoreSharing(ctx, store.ID, SharingNone, nil); err != nil {
		t.Fatal(err)
	}
	if stranded, _ := db.StrandedRepositories(ctx, store.ID); len(stranded) != 1 || stranded[0].QualifiedName() != "payroll/files" {
		t.Errorf("stranded once withdrawn = %+v, want payroll/files", stranded)
	}
	if kept, err := db.RepositoryByName(ctx, payroll.ID, "files"); err != nil || kept.BlobStoreID != store.ID {
		t.Errorf("payroll/files after the withdrawal = %+v, %v; want it still in the store", kept, err)
	}
	if slugs, _ := db.BlobStoreShares(ctx, store.ID); len(slugs) != 0 {
		t.Errorf("shares once withdrawn = %v, want none", slugs)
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

func TestOrganizationsBelowFollowTheTreeDownOnly(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	parent, child, _ := tree(t, db)
	grandchild, err := db.CreateOrganization(ctx, Organization{Slug: "payroll", Name: "Payroll", ParentID: child.ID})
	if err != nil {
		t.Fatal(err)
	}
	slugs := func(o Organization) []string {
		t.Helper()
		below, err := db.OrganizationsBelow(ctx, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, b := range below {
			out = append(out, b.Slug)
		}
		return out
	}
	if got := slugs(parent); !slices.Equal(got, []string{"payroll", "treasury"}) {
		t.Errorf("below the ministry = %v, want payroll and treasury, not itself nor acme", got)
	}
	if got := slugs(grandchild); len(got) != 0 {
		t.Errorf("below payroll = %v, want none", got)
	}
}

func TestLeavingAnOrganizationDropsItsPermissionsAndTokensOnly(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	_, _, other := tree(t, db)
	ann, err := SealNewUser(ctx, db.pool, db.keys, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO users (`+UserNameInsertColumns+`, password_hash) OVERRIDING SYSTEM VALUE VALUES ($1, $2, $3, $4, $5, $6, 'x')`,
		ann.Values()...); err != nil {
		t.Fatal(err)
	}
	userID := ann.ID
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
	keys := sealtest.Keyring(t)
	if _, err := migrate(ctx, pool, before, keys); err != nil {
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
	if _, err := Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := New(pool, keys)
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
	if s, err := db.BlobStoreByName(ctx, org.ID, "default"); err != nil || s.Organization != DefaultOrganization {
		t.Errorf("blob store default = %+v, %v; want it owned by default", s, err)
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
