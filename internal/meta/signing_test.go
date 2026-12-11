// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"testing"
	"time"
)

func TestAReplacedSigningKeySignsOnlyAsLongAsItsTransition(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "apt", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := db.SigningKeys(ctx, repo); err != nil || len(keys) != 0 {
		t.Fatalf("keys of a repository given none = %+v, %v", keys, err)
	}
	if _, err := db.SetSigningKey(ctx, repo, "A", "key a", 0); err != nil {
		t.Fatal(err)
	}
	// A periodic rotation: the old key signs on for the transition, after the new one.
	if _, err := db.SetSigningKey(ctx, repo, "B", "key b", 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	keys, err := db.SigningKeys(ctx, repo)
	if err != nil || len(keys) != 2 || keys[0].Fingerprint != "B" || keys[0].RetiresAt != nil || keys[1].Fingerprint != "A" || keys[1].RetiresAt == nil || keys[1].Private != "key a" {
		t.Fatalf("keys in a transition = %+v, %v; want B current, then A retiring", keys, err)
	}
	if left := time.Until(*keys[1].RetiresAt); left < 29*24*time.Hour || left > 31*24*time.Hour {
		t.Errorf("A retires in %v, want 30 days", left)
	}
	// A transition over: the retired key signs no more, and is dropped at the next change.
	if _, err := db.pool.Exec(ctx, `UPDATE signing_keys SET retires_at = now() - interval '1 second' WHERE fingerprint = 'A'`); err != nil {
		t.Fatal(err)
	}
	if keys, err := db.SigningKeys(ctx, repo); err != nil || len(keys) != 1 || keys[0].Fingerprint != "B" {
		t.Errorf("keys once A retired = %+v, %v; want B alone", keys, err)
	}
	// The next rotation drops A, retired already, and retires B.
	if _, err := db.SetSigningKey(ctx, repo, "B2", "key b2", time.Hour); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE repository_id = $1`, repo.ID).Scan(&rows); err != nil || rows != 2 {
		t.Errorf("rows after a second rotation = %d, %v; want B2 and B, A gone", rows, err)
	}
	if _, err := db.SetSigningKey(ctx, repo, "X", "key x", -time.Hour); err == nil {
		t.Error("a negative transition was taken")
	}
	// A leak: every older key goes at once.
	if _, err := db.SetSigningKey(ctx, repo, "C", "key c", 0); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM signing_keys WHERE repository_id = $1`, repo.ID).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("rows after an immediate replacement = %d, %v; want C alone", rows, err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM repositories WHERE id = $1`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM signing_keys`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("keys of a deleted repository = %d, %v; want none", rows, err)
	}
}

func TestATamperedSigningKeyDoesNotOpen(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "apt", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	k, err := db.SetSigningKey(ctx, repo, "A", "key a", 0)
	if err != nil {
		t.Fatal(err)
	}
	tamper(t, db, "signing_keys", "key_sealed", k.ID)
	if _, err := db.SigningKeys(ctx, repo); err == nil {
		t.Error("a tampered signing key must not open")
	}
	if _, err := db.SetSigningKey(ctx, Repository{ID: repo.ID, OrganizationID: 999999, Name: "x"}, "B", "b", 0); err == nil {
		t.Error("a key for an organization that does not exist must be refused")
	}
}

func TestAFailureToReachTheDatabaseIsReturnedNotTakenForNoKey(t *testing.T) {
	db, bs, orgID := newDB(t)
	repo, err := db.CreateRepository(context.Background(), Repository{OrganizationID: orgID, Name: "apt", Format: "raw", Type: Hosted, BlobStoreID: bs.ID})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if keys, err := db.SigningKeys(ctx, repo); err == nil {
		t.Errorf("keys read with no database = %+v, want the failure, not an empty list", keys)
	}
	if keys, err := db.SigningFingerprints(ctx, []int64{repo.ID}); err == nil {
		t.Errorf("fingerprints read with no database = %+v, want the failure", keys)
	}
	if _, err := db.SetSigningKey(ctx, repo, "A", "key a", 0); err == nil {
		t.Error("a key set with no database answered no failure")
	}
}
