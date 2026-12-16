// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
)

// newDB migrates a test database and gives a blob store and the ID of the default organization.
func newDB(
	t *testing.T,
) (*DB, BlobStore, int64) {
	t.Helper()
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := New(pool, keys)
	org, err := db.OrganizationBySlug(ctx, DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "/data"}`)})
	if err != nil {
		t.Fatal(err)
	}
	return db, bs, org.ID
}

func digest(
	c string,
) blob.Digest {
	return blob.Digest(strings.Repeat(c, 64))
}

func TestRepositoriesRoundTrip(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	proxy, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "central", Format: "maven", Type: Proxy, BlobStoreID: bs.ID, RemoteURL: "https://repo1.maven.org/maven2/", MetadataMaxAge: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.RepositoryByName(ctx, org, "central")
	if err != nil {
		t.Fatal(err)
	}
	if got != proxy {
		t.Errorf("RepositoryByName = %+v, want %+v", got, proxy)
	}
	if _, err := db.RepositoryByName(ctx, org, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown repository = %v, want ErrNotFound", err)
	}
	stored, err := db.BlobStore(ctx, bs.ID)
	if err != nil || stored.Name != "default" || stored.Type != "file" {
		t.Errorf("BlobStore = %+v, %v", stored, err)
	}
	if _, err := db.BlobStore(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown blob store = %v, want ErrNotFound", err)
	}
}

func TestGroupMembersKeepTheirOrder(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	var ids []int64
	for _, name := range []string{"c", "a", "b"} {
		r, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: name, Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	g, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "g", Format: "raw", Type: Group})
	if err != nil {
		t.Fatal(err)
	}
	for _, order := range [][]int64{ids, {ids[2], ids[0]}} {
		if err := db.SetGroupMembers(ctx, g.ID, order); err != nil {
			t.Fatal(err)
		}
		members, err := db.GroupMembers(ctx, g.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, m := range members {
			got = append(got, m.ID)
		}
		if !slices.Equal(got, order) {
			t.Errorf("members %v, want %v", got, order)
		}
	}
	h, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Group})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMembers(ctx, h.ID, []int64{ids[1], ids[2]}); err != nil {
		t.Fatal(err)
	}
	names, err := db.GroupMemberNames(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || !slices.Equal(names[g.ID], []string{"b", "c"}) || !slices.Equal(names[h.ID], []string{"a", "b"}) {
		t.Errorf("GroupMemberNames = %v, want g [b c] and h [a b]", names)
	}
}

func TestSaveAssetReplacesThePathAndRecordsTheBlob(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []blob.Digest{digest("a"), digest("b")} {
		if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: "f", Blob: blob.Info{Digest: d, Size: 3}, ContentType: "text/plain"}); err != nil {
			t.Fatal(err)
		}
	}
	a, err := db.Asset(ctx, repo.ID, "f")
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest != digest("b") || a.Size != 3 || a.ContentType != "text/plain" {
		t.Errorf("Asset = %+v, want the second blob", a)
	}
	var blobs int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM blobs WHERE blob_store_id = $1`, bs.ID).Scan(&blobs); err != nil {
		t.Fatal(err)
	}
	if blobs != 2 {
		t.Errorf("%d blobs recorded, want 2: the replaced one waits for the orphan purge", blobs)
	}
}

func TestTheStateOfAnIndexChangesWithEveryEntryAddedDeletedOrReplaced(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "apt", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	save := func(path string, content string, attributes string) {
		t.Helper()
		in := AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest(content), Size: 1}, ContentType: "x"}
		if attributes != "" {
			in.Attributes = []byte(attributes)
		}
		if _, err := uploaded(ctx, db, in); err != nil {
			t.Fatal(err)
		}
	}
	states := map[string]string{}
	state := func(step string) {
		t.Helper()
		s, err := db.IndexedState(ctx, repo.ID, "pool/")
		if err != nil {
			t.Fatal(err)
		}
		for earlier, seen := range states {
			if seen == s {
				t.Errorf("the state after %s is the one after %s: %s", step, earlier, s)
			}
		}
		states[step] = s
	}
	state("nothing")
	save("pool/a.deb", "a", `{"n": 1}`)
	state("an addition")
	save("pool/b.deb", "b", `{"n": 2}`)
	state("a second addition")
	if err := db.DeleteAsset(ctx, repo.ID, "pool/a.deb"); err != nil {
		t.Fatal(err)
	}
	state("a deletion")
	// Replaced in place, as a save without New does.
	save("pool/b.deb", "c", `{"n": 3}`)
	state("a replacement")
	if err := db.DeleteAsset(ctx, repo.ID, "pool/b.deb"); err != nil {
		t.Fatal(err)
	}
	save("pool/a.deb", "a", `{"n": 1}`)
	state("a deletion and an addition")
	// An entry out of the prefix or of no attributes is no entry of the index.
	before := states["a deletion and an addition"]
	save("other/x", "x", `{}`)
	save("pool/raw", "r", "")
	if s, _ := db.IndexedState(ctx, repo.ID, "pool/"); s != before {
		t.Errorf("an asset out of the index changed its state: %s, then %s", before, s)
	}
}

func TestDeletingTheLastAssetOfAComponentDeletesIt(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "maven", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	c := &ComponentKey{Namespace: "org.example", Name: "lib", Version: "1.0"}
	for _, path := range []string{"lib-1.0.jar", "lib-1.0.pom"} {
		if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest("a"), Size: 1}, ContentType: "x", Component: c}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM components`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("two assets of one component made %d components", count())
	}
	if err := db.DeleteAsset(ctx, repo.ID, "lib-1.0.jar"); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Error("component deleted while it still holds an asset")
	}
	if err := db.DeleteAsset(ctx, repo.ID, "lib-1.0.pom"); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Error("component kept after its last asset was deleted")
	}
	if err := db.DeleteAsset(ctx, repo.ID, "lib-1.0.pom"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting a missing asset = %v, want ErrNotFound", err)
	}
}

func TestListingAndDeletingRepositories(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	b, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "b", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "a", Format: "raw", Type: Group})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMembers(ctx, g.ID, []int64{b.ID}); err != nil {
		t.Fatal(err)
	}
	repos, err := db.Repositories(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0] != g || repos[1] != b {
		t.Errorf("Repositories = %+v, want a then b", repos)
	}
	// A deleted member leaves its groups; the others keep their place.
	c, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "c", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetGroupMembers(ctx, g.ID, []int64{b.ID, c.ID}); err != nil {
		t.Fatal(err)
	}
	if groups, err := db.GroupsOf(ctx, b.ID); err != nil || len(groups) != 1 || groups[0] != "a" {
		t.Errorf("GroupsOf(b) = %v, %v, want [a]", groups, err)
	}
	if err := db.DeleteRepository(ctx, b.ID); err != nil {
		t.Fatalf("deleting a group member = %v", err)
	}
	if members, _ := db.GroupMembers(ctx, g.ID); len(members) != 1 || members[0].ID != c.ID {
		t.Errorf("members after deleting b = %+v, want c alone", members)
	}
	if err := db.DeleteRepository(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRepository(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteRepository(ctx, g.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting a missing repository = %v, want ErrNotFound", err)
	}
	if _, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "d", Format: "raw", Type: Hosted, BlobStoreID: bs.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "d", Format: "raw", Type: Hosted, BlobStoreID: bs.ID}); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate name = %v, want ErrConflict", err)
	}
	stores, err := db.BlobStores(ctx)
	if err != nil || len(stores) != 1 || stores[0].Name != "default" {
		t.Errorf("BlobStores = %+v, %v", stores, err)
	}
}

func TestChildrenListsOneLevelFoldersFirst(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	for path, size := range map[string]int64{"readme": 1, "org/a/1.jar": 10, "org/a/2.jar": 20, "org/b.txt": 3, "orga": 4} {
		if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest("a"), Size: size}, ContentType: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	// First is checked apart: when the first asset at or under each entry was stored.
	first := func(entry string) time.Time {
		var earliest time.Time
		for _, p := range []string{"readme", "org/a/1.jar", "org/a/2.jar", "org/b.txt", "orga"} {
			if p != entry && !strings.HasPrefix(p, entry+"/") {
				continue
			}
			a, err := db.Asset(ctx, repo.ID, p)
			if err != nil {
				t.Fatal(err)
			}
			if earliest.IsZero() || a.CreatedAt.Before(earliest) {
				earliest = a.CreatedAt
			}
		}
		return earliest
	}
	check := func(prefix string, got []Entry, want []Entry) {
		t.Helper()
		for i := range got {
			if want := first(prefix + got[i].Name); !got[i].First.Equal(want) {
				t.Errorf("%s%s first stored at %v, want %v", prefix, got[i].Name, got[i].First, want)
			}
			got[i].First = time.Time{}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q = %+v, want %+v", prefix, got, want)
		}
	}
	root, err := db.Children(ctx, repo.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	check("", root, []Entry{{Name: "org", Dir: true}, {Name: "orga", Size: 4}, {Name: "readme", Size: 1}})
	folder, err := db.Children(ctx, repo.ID, "org/")
	if err != nil {
		t.Fatal(err)
	}
	check("org/", folder, []Entry{{Name: "a", Dir: true}, {Name: "b.txt", Size: 3}})
}

func TestSearchAssetsMatchesLiterallyAmongTheGivenRepositories(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	var ids []int64
	for _, name := range []string{"open", "closed"} {
		repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: name, Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, repo.ID)
		for _, path := range []string{"lib/Foo_1.0.jar", "lib/foox1.0.jar"} {
			if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest("a"), Size: 1}, ContentType: "x"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	hits, err := db.SearchAssets(ctx, "foo_1", ids[:1], 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Repository != "default/open" || hits[0].Path != "lib/Foo_1.0.jar" {
		t.Errorf("hits = %+v, want only open's Foo_1.0.jar: _ is literal and closed is not searched", hits)
	}
	if hits, _ := db.SearchAssets(ctx, "jar", ids, 3); len(hits) != 3 {
		t.Errorf("limit 3 returned %d hits", len(hits))
	}
}

func TestAssetsUnderAPrefixAtAnyDepth(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"pkg/a/1.0/a.whl", "pkg/a/2.0/a.tar.gz", "pkg/ab/1.0/ab.whl", "other"} {
		if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: p, Blob: blob.Info{Digest: digest("a"), Size: 1}, ContentType: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	assets, err := db.AssetsUnder(ctx, repo.ID, "pkg/a/")
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, a := range assets {
		paths = append(paths, a.Path)
	}
	if !slices.Equal(paths, []string{"pkg/a/1.0/a.whl", "pkg/a/2.0/a.tar.gz"}) {
		t.Errorf("AssetsUnder = %v", paths)
	}
}

// uploaded records an asset as an upload does, its blob reserved first, without storing any content.
func uploaded(
	ctx context.Context,
	db *DB,
	in AssetInput,
) (Asset, error) {
	if err := db.ReserveBlob(ctx, in.Repository.BlobStoreID, in.Blob); err != nil {
		return Asset{}, err
	}
	return db.SaveAsset(ctx, in)
}

func TestCleanupQueries(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID, CleanupUnusedDays: 7})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: "stale", Blob: blob.Info{Digest: digest("a"), Size: 1}, ContentType: "x"})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: "fresh", Blob: blob.Info{Digest: digest("b"), Size: 1}, ContentType: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE assets SET verified_at = now() - interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	if err := db.TouchDownload(ctx, fresh.ID); err != nil {
		t.Fatal(err)
	}
	var touched int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM assets WHERE last_downloaded_at IS NOT NULL`).Scan(&touched); err != nil || touched != 1 {
		t.Fatalf("TouchDownload marked %d assets, %v", touched, err)
	}

	deleted, err := db.DeleteUnusedAssets(ctx)
	if err != nil || deleted != 1 {
		t.Errorf("DeleteUnusedAssets = %d, %v, want the stale asset", deleted, err)
	}
	var orphans []blob.Digest
	collect := func(d blob.Digest) error {
		orphans = append(orphans, d)
		return nil
	}
	n, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, collect)
	if err != nil || n != 1 || !slices.Equal(orphans, []blob.Digest{stale.Digest}) {
		t.Errorf("PurgeOrphanBlobs = %d %v, %v, want the stale asset's blob", n, orphans, err)
	}
	if n, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, collect); err != nil || n != 0 {
		t.Errorf("second purge = %d, %v, want nothing", n, err)
	}
}

func TestStatsCountASharedBlobOncePerBlobStore(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	other, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: org, Name: "other", Type: "file", Config: []byte(`{"path": "/other"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range []Repository{
		{Name: "a", Format: "raw", Type: Hosted, BlobStoreID: bs.ID},
		{Name: "b", Format: "raw", Type: Hosted, BlobStoreID: bs.ID},
		{Name: "c", Format: "raw", Type: Hosted, BlobStoreID: other.ID},
		{Name: "hidden", Format: "raw", Type: Hosted, BlobStoreID: bs.ID},
	} {
		r.OrganizationID = org
		repo, err := db.CreateRepository(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if r.Name != "hidden" {
			ids = append(ids, repo.ID)
		}
		// The same 10 bytes everywhere, plus 5 bytes of its own in a.
		inputs := []AssetInput{{Repository: repo, Path: "shared", Blob: blob.Info{Digest: digest("a"), Size: 10}, ContentType: "text/plain"}}
		if r.Name == "a" {
			inputs = append(inputs, AssetInput{Repository: repo, Path: "own", Blob: blob.Info{Digest: digest("b"), Size: 5}, ContentType: "text/plain"})
		}
		for _, in := range inputs {
			if _, err := uploaded(ctx, db, in); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := db.Stats(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	// a, b and c: 4 assets of 35 bytes; the shared blob is held once in each of the two stores.
	if want := (Stats{Assets: 4, Bytes: 35, Stored: 25}); got != want {
		t.Errorf("Stats = %+v, want %+v", got, want)
	}
	if empty, err := db.Stats(ctx, nil); err != nil || empty != (Stats{}) {
		t.Errorf("Stats of no repository = %+v, %v", empty, err)
	}
}

func TestAnAssetTellsItsComponentAndLastDownload(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "maven2", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	key := ComponentKey{Namespace: "org.example", Name: "lib", Version: "1.0"}
	saved, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: "org/example/lib/1.0/lib-1.0.jar", Blob: blob.Info{Digest: digest("c"), Size: 1}, ContentType: "application/java-archive", Component: &key})
	if err != nil {
		t.Fatal(err)
	}
	if saved.LastDownloadedAt != nil {
		t.Errorf("a new asset was downloaded at %v", saved.LastDownloadedAt)
	}
	if c, err := db.Component(ctx, saved.ComponentID); err != nil || c != key {
		t.Errorf("Component = %+v, %v, want %+v", c, err, key)
	}
	if _, err := db.Component(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown component = %v, want ErrNotFound", err)
	}
	if err := db.TouchDownload(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	read, err := db.Asset(ctx, repo.ID, saved.Path)
	if err != nil || read.LastDownloadedAt == nil || time.Since(*read.LastDownloadedAt) > time.Minute {
		t.Errorf("after a download, LastDownloadedAt = %v, %v", read.LastDownloadedAt, err)
	}
}

func TestSavingAnAssetNotifiesTheChannelOfItsSchema(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "h", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := ListenAssets(ctx, conn.Conn()); err != nil {
		t.Fatal(err)
	}
	// A path too long for a notification is saved all the same, without an event.
	long := strings.Repeat("d/", 4000) + "f"
	for _, path := range []string{long, "org/lib.jar"} {
		if _, err := uploaded(ctx, db, AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest("e"), Size: 7}, ContentType: "text/plain"}); err != nil {
			t.Fatalf("save %d bytes of path: %v", len(path), err)
		}
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := conn.Conn().WaitForNotification(wait)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"repository_id":` + strconv.FormatInt(repo.ID, 10) + `,"repository":"default/h","path":"org/lib.jar","size":7}`
	if n.Payload != want {
		t.Errorf("payload = %s, want %s", n.Payload, want)
	}
}

func TestDeletingByDigestTakesTheEntriesOfThatContentUnderThePrefixAndTheirEmptyComponents(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "images", Format: "docker", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"app/manifests/1.0": "m", "app/manifests/latest": "m", "app/manifests/2.0": "n", "other/manifests/1.0": "m"} {
		in := AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest(content), Size: 1}, ContentType: "x", Component: &ComponentKey{Name: path, Version: "v"}}
		if _, err := uploaded(ctx, db, in); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := db.DeleteAssetsWithDigest(ctx, repo.ID, "app/manifests/", digest("m"))
	if err != nil || deleted != 2 {
		t.Fatalf("deleted %d, %v; want the two entries of m under app", deleted, err)
	}
	var paths []string
	if err := db.pool.QueryRow(ctx, `SELECT array_agg(path ORDER BY path) FROM assets WHERE repository_id = $1`, repo.ID).Scan(&paths); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, " ") != "app/manifests/2.0 other/manifests/1.0" {
		t.Errorf("left %q", paths)
	}
	var components int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM components WHERE repository_id = $1`, repo.ID).Scan(&components); err != nil || components != 2 {
		t.Errorf("%d components left, %v; want those of the two entries left", components, err)
	}
	if deleted, err := db.DeleteAssetsWithDigest(ctx, repo.ID, "app/manifests/", digest("m")); err != nil || deleted != 0 {
		t.Errorf("deleting again = %d, %v", deleted, err)
	}
}

func TestTheIndexedAssetsDirectlyUnderAPrefixLeaveItsSubFoldersOut(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: org, Name: "apk", Format: "alpine", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{"main/x86_64/a.apk": "a", "main/x86_64/extra/x86_64/b.apk": "b", "main/x86_64x/c.apk": "c"} {
		in := AssetInput{Repository: repo, Path: path, Blob: blob.Info{Digest: digest(content), Size: 1}, ContentType: "x", Attributes: []byte(`{}`)}
		if _, err := uploaded(ctx, db, in); err != nil {
			t.Fatal(err)
		}
	}
	assets, err := db.IndexedAssetsDirectlyUnder(ctx, repo.ID, "main/x86_64/")
	if err != nil || len(assets) != 1 || assets[0].Path != "main/x86_64/a.apk" {
		t.Errorf("right under main/x86_64/ = %+v, %v", assets, err)
	}
}
