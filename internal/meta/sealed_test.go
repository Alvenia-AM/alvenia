// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// addUser records a user the way auth does, without a usable password.
func addUser(
	t *testing.T,
	db *DB,
	name string,
) int64 {
	t.Helper()
	ctx := context.Background()
	u, err := SealNewUser(ctx, db.pool, db.keys, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO users (`+UserNameInsertColumns+`, password_hash) OVERRIDING SYSTEM VALUE
		VALUES ($1, $2, $3, $4, $5, $6, 'x')`, u.Values()...); err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func TestNoSealedValueIsStoredInClear(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	org, err := db.CreateOrganization(ctx, Organization{Slug: "acme", Name: "Acme Secret Branch"})
	if err != nil {
		t.Fatal(err)
	}
	user := addUser(t, db, "ann-secret-name")
	if err := db.SetMembership(ctx, user, org.ID, OrgAdmin); err != nil {
		t.Fatal(err)
	}
	config := `{"endpoint": "s3.secret-host.example", "bucket": "secret-bucket", "access_key": "AKSECRETID", "secret_key": "TOPSECRET"}`
	if _, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: org.ID, Name: "s3", Type: "s3", Config: []byte(config)}); err != nil {
		t.Fatal(err)
	}
	var dump string
	if err := db.pool.QueryRow(ctx, `SELECT concat((SELECT string_agg(t::text, ' ') FROM organizations t), (SELECT string_agg(t::text, ' ') FROM users t),
		(SELECT string_agg(t::text, ' ') FROM blob_stores t))`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"Acme Secret Branch", "ann-secret-name", "s3.secret-host.example", "secret-bucket", "AKSECRETID", "TOPSECRET", "Default", "/data"} {
		if strings.Contains(dump, secret) || strings.Contains(dump, hex.EncodeToString([]byte(secret))) {
			t.Errorf("%q is stored in clear", secret)
		}
	}
	// And all of it opens again.
	if s, err := db.BlobStoreByName(ctx, org.ID, "s3"); err != nil || string(s.Config) != config {
		t.Errorf("the blob store reads back as %s, %v", s.Config, err)
	}
	if members, err := db.Members(ctx, org.ID); err != nil || len(members) != 1 || members[0].Username != "ann-secret-name" {
		t.Errorf("members = %+v, %v", members, err)
	}
	if o, err := db.OrganizationBySlug(ctx, "acme"); err != nil || o.Name != "Acme Secret Branch" {
		t.Errorf("acme = %+v, %v", o, err)
	}
}

func TestASealedValueMovedToAnotherRowNoLongerOpens(t *testing.T) {
	db, _, orgID := newDB(t)
	ctx := context.Background()
	other, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: orgID, Name: "other", Type: "file", Config: []byte(`{"path": "/other"}`)})
	if err != nil {
		t.Fatal(err)
	}
	// Both the value and its DEK are copied: the row id bound to them still tells them apart.
	if _, err := db.pool.Exec(ctx, `UPDATE blob_stores b SET dek = s.dek, config_sealed = s.config_sealed
		FROM blob_stores s WHERE s.organization_id = $1 AND s.name = 'default' AND b.id = $2`, orgID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BlobStore(ctx, other.ID); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a configuration copied from another blob store = %v, want ErrOpen", err)
	}
}

func TestAnOrganizationWhoseKeyIsGoneCanNoLongerBeRead(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	// Its key replaced by another, as if the original were deleted.
	_, other, err := db.keys.Wrap(seal.NewKey(), orgKeyAAD(orgID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE organizations SET key_wrapped = $2 WHERE id = $1`, orgID, other); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BlobStore(ctx, bs.ID); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a blob store of the organization = %v, want ErrOpen", err)
	}
	if _, err := db.OrganizationBySlug(ctx, DefaultOrganization); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("the organization's name = %v, want ErrOpen", err)
	}
}

func TestAMemberWhoseNameDoesNotOpenIsNeitherListedAsAnotherNorLeftOut(t *testing.T) {
	// The name tampered, or the DEK that opens it.
	for _, column := range []string{"username_sealed", "dek"} {
		t.Run(column, func(t *testing.T) {
			db, _, orgID := newDB(t)
			ctx := context.Background()
			id := addUser(t, db, "ann")
			if err := db.SetMembership(ctx, id, orgID, OrgAdmin); err != nil {
				t.Fatal(err)
			}
			tamper(t, db, "users", column, id)
			if _, err := db.Members(ctx, orgID); !errors.Is(err, seal.ErrOpen) {
				t.Errorf("the members = %v, want ErrOpen", err)
			}
			if _, err := db.Administrators(ctx); !errors.Is(err, seal.ErrOpen) {
				t.Errorf("the administrators = %v, want ErrOpen", err)
			}
			if _, err := db.MemberByName(ctx, orgID, "ann"); !errors.Is(err, seal.ErrOpen) {
				t.Errorf("ann found by name = %v, want ErrOpen", err)
			}
		})
	}
}

func TestNoValueIsSealedUnderAnOrganizationKeyThatDoesNotOpen(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	if _, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: orgID + 1000, Name: "x", Type: "file", Config: []byte(`{}`)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a blob store of an unknown organization = %v, want ErrNotFound", err)
	}
	if err := db.UpdateBlobStoreConfig(ctx, bs.ID+1000, []byte(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Errorf("the update of an unknown blob store = %v, want ErrNotFound", err)
	}
	tamper(t, db, "organizations", "key_wrapped", orgID)
	if _, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: orgID, Name: "other", Type: "file", Config: []byte(`{"path": "/other"}`)}); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a blob store under a key that does not open = %v, want ErrOpen", err)
	}
	if err := db.UpdateBlobStoreConfig(ctx, bs.ID, []byte(`{"path": "/moved"}`)); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("an update under a key that does not open = %v, want ErrOpen", err)
	}
	if _, err := db.BlobStores(ctx); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("the list of blob stores under a key that does not open = %v, want ErrOpen", err)
	}
}

func TestRotatingTheMasterKeyRewrapsKeysAndLetsTheOldOneGo(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	oldKEK, newKEK, index := seal.NewKey(), seal.NewKey(), map[int32][]byte{1: seal.NewKey()}
	keyring := func(keks map[int32][]byte) *seal.Keyring {
		t.Helper()
		k, err := seal.New(keks, index)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	before := New(pool, keyring(map[int32][]byte{1: oldKEK}))
	if _, err := Migrate(ctx, pool, before.keys); err != nil {
		t.Fatal(err)
	}
	org, err := before.OrganizationBySlug(ctx, DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := before.CreateBlobStore(ctx, BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "/data"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := before.SetMembership(ctx, addUser(t, before, "ann"), org.ID, OrgMember); err != nil {
		t.Fatal(err)
	}
	only := New(pool, keyring(map[int32][]byte{2: newKEK}))
	if _, err := only.BlobStore(ctx, bs.ID); !errors.Is(err, seal.ErrOpen) {
		t.Fatalf("read with the new KEK alone before the rotation = %v, want ErrOpen", err)
	}

	during := New(pool, keyring(map[int32][]byte{1: oldKEK, 2: newKEK}))
	n, err := during.RewrapKeys(ctx)
	if err != nil || n != 2 {
		t.Fatalf("rewrapped %d keys, %v; want 2: the organization's and ann's", n, err)
	}
	if n, err := during.RewrapKeys(ctx); err != nil || n != 0 {
		t.Errorf("a second rotation rewrapped %d, %v; want 0", n, err)
	}
	if s, err := only.BlobStore(ctx, bs.ID); err != nil || string(s.Config) != `{"path": "/data"}` {
		t.Errorf("the blob store with the new KEK alone = %s, %v", s.Config, err)
	}
	if members, err := only.Members(ctx, org.ID); err != nil || len(members) != 1 || members[0].Username != "ann" {
		t.Errorf("members with the new KEK alone = %+v, %v", members, err)
	}
}

func TestTheMigrationSealsTheValuesWrittenInClear(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	before := fstest.MapFS{}
	err := fs.WalkDir(migrationFiles, "migrations", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Compare(d.Name(), "0007") >= 0 {
			return err
		}
		data, err := fs.ReadFile(migrationFiles, path)
		before[path] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := seal.New(map[int32][]byte{1: seal.NewKey()}, map[int32][]byte{1: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate(ctx, pool, before, keys); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO users (username, password_hash, platform_admin) VALUES ('ann', 'x', true)`,
		`INSERT INTO memberships (user_id, organization_id, role) SELECT u.id, o.id, 'admin' FROM users u, organizations o`,
		`INSERT INTO blob_stores (organization_id, name, type, config) SELECT id, 's3', 's3', '{"secret_key": "TOPSECRET"}' FROM organizations`,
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
	if err != nil || org.Name != "Default" {
		t.Fatalf("default = %+v, %v", org, err)
	}
	if s, err := db.BlobStoreByName(ctx, org.ID, "s3"); err != nil || string(s.Config) != `{"secret_key": "TOPSECRET"}` {
		t.Errorf("the blob store = %s, %v", s.Config, err)
	}
	if m, err := db.MemberByName(ctx, org.ID, "ann"); err != nil || m.Role != OrgAdmin {
		t.Errorf("ann, found by name = %+v, %v", m, err)
	}
	var clear int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND (table_name, column_name) IN (('organizations', 'name'), ('users', 'username'), ('blob_stores', 'config'))`).Scan(&clear); err != nil {
		t.Fatal(err)
	}
	if clear != 0 {
		t.Errorf("%d columns in clear are left", clear)
	}
}
