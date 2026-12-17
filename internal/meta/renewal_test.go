// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal"
)

const year = 365 * 24 * time.Hour

// sealedBytes reads what a row holds: its wrapped key or DEK, and its sealed value.
func sealedBytes(
	t *testing.T,
	db *DB,
	sql string,
	args ...any,
) (key []byte, dek []byte, value []byte) {
	t.Helper()
	if err := db.pool.QueryRow(context.Background(), sql, args...).Scan(&key, &dek, &value); err != nil {
		t.Fatal(err)
	}
	return key, dek, value
}

func TestKeysPastTheirAgeAreRenewedAndTheirValuesStillOpen(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	if err := db.SetMembership(ctx, addUser(t, db, "ann"), orgID, OrgMember); err != nil {
		t.Fatal(err)
	}
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "apt", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSigningKey(ctx, repo, "F1", "private key", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRemoteCredentials(ctx, repo, &RemoteCredentials{Type: RemoteBearer, Token: "remote token"}); err != nil {
		t.Fatal(err)
	}
	cert := ClientCertificate{CertificateInfo: CertificateInfo{Subject: "CN=ci", NotAfter: time.Now().Add(time.Hour).Truncate(time.Second), Fingerprint: "ab"}, Chain: "chain", PrivateKey: "private"}
	if err := db.SetClientCertificate(ctx, repo, &cert); err != nil {
		t.Fatal(err)
	}
	if r, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year}); err != nil || r != (KeyRotation{}) {
		t.Fatalf("a rotation of fresh keys = %+v, %v; want nothing done", r, err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE organizations SET key_rotated_at = now() - interval '2 years', dek_rotated_at = now() - interval '2 years';
		UPDATE users SET dek_rotated_at = now() - interval '2 years'; UPDATE blob_stores SET dek_rotated_at = now() - interval '2 years';
		UPDATE signing_keys SET dek_rotated_at = now() - interval '2 years'; UPDATE remote_credentials SET dek_rotated_at = now() - interval '2 years';
		UPDATE remote_certificates SET dek_rotated_at = now() - interval '2 years'`); err != nil {
		t.Fatal(err)
	}
	if s, err := db.KeyStatus(ctx, year); err != nil || s.DueOrgKeys != 1 || s.DueDEKs != 6 {
		t.Fatalf("status = %+v, %v; want the organization key and 6 DEKs due", s, err)
	}
	orgKey, orgDEK, orgName := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID)
	_, storeDEK, config := sealedBytes(t, db, `SELECT ''::bytea, dek, config_sealed FROM blob_stores WHERE id = $1`, bs.ID)
	_, userDEK, userName := sealedBytes(t, db, `SELECT ''::bytea, dek, username_sealed FROM users`)
	_, signingDEK, signingKey := sealedBytes(t, db, `SELECT ''::bytea, dek, key_sealed FROM signing_keys`)
	_, remoteDEK, remote := sealedBytes(t, db, `SELECT ''::bytea, dek, credentials_sealed FROM remote_credentials`)
	_, certDEK, certKey := sealedBytes(t, db, `SELECT ''::bytea, dek, key_sealed FROM remote_certificates`)

	r, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year})
	if err != nil || r != (KeyRotation{OrgKeys: 1, DEKs: 6}) {
		t.Fatalf("rotation = %+v, %v; want the organization key and 6 DEKs", r, err)
	}
	newOrgKey, newOrgDEK, newOrgName := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID)
	_, newStoreDEK, newConfig := sealedBytes(t, db, `SELECT ''::bytea, dek, config_sealed FROM blob_stores WHERE id = $1`, bs.ID)
	_, newUserDEK, newUserName := sealedBytes(t, db, `SELECT ''::bytea, dek, username_sealed FROM users`)
	_, newSigningDEK, newSigningKey := sealedBytes(t, db, `SELECT ''::bytea, dek, key_sealed FROM signing_keys`)
	_, newRemoteDEK, newRemote := sealedBytes(t, db, `SELECT ''::bytea, dek, credentials_sealed FROM remote_credentials`)
	_, newCertDEK, newCertKey := sealedBytes(t, db, `SELECT ''::bytea, dek, key_sealed FROM remote_certificates`)
	for name, pair := range map[string][2][]byte{
		"organization key": {orgKey, newOrgKey}, "organization DEK": {orgDEK, newOrgDEK}, "organization name": {orgName, newOrgName},
		"blob store DEK": {storeDEK, newStoreDEK}, "configuration": {config, newConfig},
		"user DEK": {userDEK, newUserDEK}, "user name": {userName, newUserName},
		"signing DEK": {signingDEK, newSigningDEK}, "signing key": {signingKey, newSigningKey},
		"remote DEK": {remoteDEK, newRemoteDEK}, "remote credentials": {remote, newRemote},
		"certificate DEK": {certDEK, newCertDEK}, "certificate key": {certKey, newCertKey},
	} {
		if bytes.Equal(pair[0], pair[1]) {
			t.Errorf("the %s is unchanged", name)
		}
	}
	if keys, err := db.SigningKeys(ctx, repo); err != nil || len(keys) != 1 || keys[0].Private != "private key" {
		t.Errorf("the signing key after the rotation = %+v, %v", keys, err)
	}
	if c, err := db.RemoteCredentials(ctx, repo); err != nil || c.Token != "remote token" || c.Type != RemoteBearer {
		t.Errorf("the remote credentials after the rotation = %+v, %v", c, err)
	}
	if c, err := db.ClientCertificate(ctx, repo); err != nil || c.PrivateKey != "private" || !c.NotAfter.Equal(cert.NotAfter) {
		t.Errorf("the client certificate after the rotation = %+v, %v", c, err)
	}
	if s, err := db.BlobStore(ctx, bs.ID); err != nil || !bytes.Contains(s.Config, []byte(`"path"`)) {
		t.Errorf("the blob store after the rotation = %s, %v", s.Config, err)
	}
	if o, err := db.OrganizationBySlug(ctx, DefaultOrganization); err != nil || o.Name != "Default" {
		t.Errorf("the organization after the rotation = %+v, %v", o, err)
	}
	if m, err := db.MemberByName(ctx, orgID, "ann"); err != nil || m.Username != "ann" {
		t.Errorf("ann after the rotation = %+v, %v", m, err)
	}
	if s, err := db.KeyStatus(ctx, year); err != nil || s.DueOrgKeys != 0 || s.DueDEKs != 0 {
		t.Errorf("status after the rotation = %+v, %v; want nothing due", s, err)
	}
	if r, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year}); err != nil || r != (KeyRotation{}) {
		t.Errorf("a second rotation = %+v, %v; want nothing done", r, err)
	}
}

// tamper flips the last byte, part of the GCM tag, of a sealed column.
func tamper(
	t *testing.T,
	db *DB,
	table string,
	column string,
	id int64,
) {
	t.Helper()
	sql := `UPDATE ` + table + ` SET ` + column + ` = set_byte(` + column + `, length(` + column + `) - 1, get_byte(` + column + `, length(` + column + `) - 1) # 255) WHERE id = $1`
	if _, err := db.pool.Exec(context.Background(), sql, id); err != nil {
		t.Fatal(err)
	}
}

func TestARotationThatCannotOpenAValueLeavesItsOrganizationAsItWas(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `UPDATE organizations SET key_rotated_at = now() - interval '2 years', dek_rotated_at = now() - interval '2 years';
		UPDATE blob_stores SET dek_rotated_at = now() - interval '2 years'`); err != nil {
		t.Fatal(err)
	}
	tamper(t, db, "blob_stores", "config_sealed", bs.ID)
	key, dek, name := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID)

	if _, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year}); !errors.Is(err, seal.ErrOpen) {
		t.Fatalf("a rotation over a tampered value = %v, want ErrOpen", err)
	}
	newKey, newDEK, newName := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID)
	if !bytes.Equal(key, newKey) || !bytes.Equal(dek, newDEK) || !bytes.Equal(name, newName) {
		t.Error("the stopped rotation renewed part of the organization")
	}
	if s, err := db.KeyStatus(ctx, year); err != nil || s.DueOrgKeys != 1 {
		t.Errorf("status after the stopped rotation = %+v, %v; want the organization key still due", s, err)
	}
}

func TestARotationStopsAtAUserItCannotOpen(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	id := addUser(t, db, "ann")
	if _, err := db.pool.Exec(ctx, `UPDATE users SET dek_rotated_at = now() - interval '2 years'`); err != nil {
		t.Fatal(err)
	}
	tamper(t, db, "users", "username_sealed", id)
	_, dek, _ := sealedBytes(t, db, `SELECT ''::bytea, dek, username_sealed FROM users WHERE id = $1`, id)
	if _, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year}); !errors.Is(err, seal.ErrOpen) {
		t.Fatalf("a rotation over a tampered user name = %v, want ErrOpen", err)
	}
	if _, newDEK, _ := sealedBytes(t, db, `SELECT ''::bytea, dek, username_sealed FROM users WHERE id = $1`, id); !bytes.Equal(dek, newDEK) {
		t.Error("the user's DEK was renewed over a name that does not open")
	}
}

func TestARotationWithoutTheMasterKeyOfAKeyTouchesNothing(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	keys, err := seal.New(map[int32][]byte{2: seal.NewKey()}, map[int32][]byte{1: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID)
	if _, err := New(db.pool, keys).RotateKeys(ctx, KeyRenewal{MaxAge: year}); !errors.Is(err, seal.ErrOpen) {
		t.Fatalf("a rotation without the master key in use = %v, want ErrOpen", err)
	}
	if newKey, _, _ := sealedBytes(t, db, `SELECT key_wrapped, dek, name_sealed FROM organizations WHERE id = $1`, orgID); !bytes.Equal(key, newKey) {
		t.Error("the organization key was rewritten")
	}
	if _, err := db.BlobStore(ctx, bs.ID); err != nil {
		t.Errorf("the blob store under its own master key after the failed rotation = %v", err)
	}
}

func TestARewrapUnderANewMasterKeyStopsAtAKeyThatDoesNotOpen(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	oldKEK, index := seal.NewKey(), map[int32][]byte{1: seal.NewKey()}
	before, err := seal.New(map[int32][]byte{1: oldKEK}, index)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(ctx, pool, before); err != nil {
		t.Fatal(err)
	}
	db := New(pool, before)
	org, err := db.OrganizationBySlug(ctx, DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	tamper(t, db, "organizations", "key_wrapped", org.ID)
	during, err := seal.New(map[int32][]byte{1: oldKEK, 2: seal.NewKey()}, index)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := New(pool, during).RewrapKeys(ctx); !errors.Is(err, seal.ErrOpen) || n != 0 {
		t.Errorf("a rewrap over a tampered key = %d, %v; want nothing rewrapped and ErrOpen", n, err)
	}
	var kekID int32
	if err := pool.QueryRow(ctx, `SELECT kek_id FROM organizations WHERE id = $1`, org.ID).Scan(&kekID); err != nil || kekID != 1 {
		t.Errorf("the organization key after the stopped rewrap is under KEK %d, %v; want 1", kekID, err)
	}
}

func TestRenewingAnOrganizationKeyAloneRewrapsItsDEKsWithoutResealingValues(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `UPDATE organizations SET key_rotated_at = now() - interval '2 years' WHERE id = $1`, orgID); err != nil {
		t.Fatal(err)
	}
	_, dek, config := sealedBytes(t, db, `SELECT ''::bytea, dek, config_sealed FROM blob_stores WHERE id = $1`, bs.ID)
	if r, err := db.RotateKeys(ctx, KeyRenewal{MaxAge: year}); err != nil || r != (KeyRotation{OrgKeys: 1}) {
		t.Fatalf("rotation = %+v, %v; want the organization key alone", r, err)
	}
	_, newDEK, newConfig := sealedBytes(t, db, `SELECT ''::bytea, dek, config_sealed FROM blob_stores WHERE id = $1`, bs.ID)
	if bytes.Equal(dek, newDEK) || !bytes.Equal(config, newConfig) {
		t.Error("the DEK is not rewrapped under the new key, or the value is sealed again")
	}
	if _, err := db.BlobStore(ctx, bs.ID); err != nil {
		t.Errorf("the blob store under the new organization key = %v", err)
	}
}

func TestNamesAreIndexedAgainUnderANewIndexKeyAndFoundAllAlong(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	kek, first, second := map[int32][]byte{1: seal.NewKey()}, seal.NewKey(), seal.NewKey()
	keyring := func(indexes map[int32][]byte) *DB {
		t.Helper()
		k, err := seal.New(kek, indexes)
		if err != nil {
			t.Fatal(err)
		}
		return New(pool, k)
	}
	before := keyring(map[int32][]byte{1: first})
	if _, err := Migrate(ctx, pool, before.keys); err != nil {
		t.Fatal(err)
	}
	org, err := before.OrganizationBySlug(ctx, DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	if err := before.SetMembership(ctx, addUser(t, before, "ann"), org.ID, OrgMember); err != nil {
		t.Fatal(err)
	}

	// Both index keys in the folder: ann, indexed under the first, is still found.
	during := keyring(map[int32][]byte{1: first, 2: second})
	if _, err := during.MemberByName(ctx, org.ID, "ann"); err != nil {
		t.Errorf("ann before the reindexing = %v", err)
	}
	if s, err := during.KeyStatus(ctx, year); err != nil || s.IndexedBy[1] != 1 || s.IndexedBy[2] != 0 {
		t.Errorf("index keys in use = %+v, %v; want ann under the first", s.IndexedBy, err)
	}
	if r, err := during.RotateKeys(ctx, KeyRenewal{MaxAge: year, Reindex: true}); err != nil || r.Reindexed != 1 {
		t.Fatalf("rotation = %+v, %v; want ann indexed again", r, err)
	}
	after := keyring(map[int32][]byte{2: second})
	if _, err := after.MemberByName(ctx, org.ID, "ann"); err != nil {
		t.Errorf("ann with the first index key removed = %v", err)
	}
	if s, err := after.KeyStatus(ctx, year); err != nil || s.IndexedBy[2] != 1 || len(s.IndexedBy) != 1 {
		t.Errorf("index keys in use = %+v, %v; want the second alone", s.IndexedBy, err)
	}
}
