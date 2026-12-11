// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// signedFormat is a format whose hosted and group repositories sign, standing for APT, Yum and Terraform.
type signedFormat struct {
	raw.Format
}

func (signedFormat) Name() string {
	return "signed"
}

func (signedFormat) SignsIndexes() {}

func TestARepositoryThatSignsGetsAKeyGeneratedOrProvided(t *testing.T) {
	a, orgID := newAdmin(t)
	ctx := context.Background()
	generated, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: orgID, Name: "apt", Format: "signed", Type: "hosted", BlobStore: "default"})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := a.SigningKeys(ctx, generated)
	if err != nil || len(keys) != 1 || keys[0].RetiresAt != nil {
		t.Fatalf("keys of a new signing repository = %+v, %v; want one current key", keys, err)
	}
	if k, err := signing.Parse(keys[0].Private); err != nil || k.Fingerprint() != keys[0].Fingerprint {
		t.Errorf("the generated key = %v, %v", k, err)
	}
	own, err := signing.Generate(signing.RSA4096, "acme")
	if err != nil {
		t.Fatal(err)
	}
	private, _ := own.Private()
	provided, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: orgID, Name: "yum", Format: "signed", Type: "hosted", BlobStore: "default", SigningKey: private})
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := a.SigningKeys(ctx, provided); err != nil || len(keys) != 1 || keys[0].Fingerprint != own.Fingerprint() {
		t.Errorf("keys of a repository given its key = %+v, %v; want that key", keys, err)
	}
	// A proxy passes its remote's signatures on, and a format that signs nothing takes no key.
	proxy, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: orgID, Name: "apt-proxy", Format: "signed", Type: "proxy", BlobStore: "default", RemoteURL: "https://deb.debian.org/debian"})
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := a.SigningKeys(ctx, proxy); err != nil || len(keys) != 0 {
		t.Errorf("keys of a proxy = %+v, %v; want none", keys, err)
	}
	for name, spec := range map[string]RepositorySpec{
		"a key for a raw repository": {OrganizationID: orgID, Name: "a", Format: "raw", Type: "hosted", BlobStore: "default", SigningKey: private},
		"an algorithm for a proxy":   {OrganizationID: orgID, Name: "b", Format: "signed", Type: "proxy", BlobStore: "default", RemoteURL: "https://x.example", SigningAlgorithm: "ed25519"},
		"an unknown algorithm":       {OrganizationID: orgID, Name: "c", Format: "signed", Type: "hosted", BlobStore: "default", SigningAlgorithm: "dsa"},
		"a key and an algorithm":     {OrganizationID: orgID, Name: "d", Format: "signed", Type: "hosted", BlobStore: "default", SigningKey: private, SigningAlgorithm: "rsa4096"},
		"a key that is no key":       {OrganizationID: orgID, Name: "e", Format: "signed", Type: "hosted", BlobStore: "default", SigningKey: "not a key"},
	} {
		if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
		if _, err := a.db.RepositoryByName(ctx, orgID, spec.Name); !errors.Is(err, meta.ErrNotFound) {
			t.Errorf("%s created the repository anyway: %v", name, err)
		}
	}
}

func TestAReplacedKeySignsOnForItsTransitionOrGoesAtOnce(t *testing.T) {
	a, orgID := newAdmin(t)
	ctx := context.Background()
	repo, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: orgID, Name: "apt", Format: "signed", Type: "hosted", BlobStore: "default"})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := a.SigningKeys(ctx, repo)
	keys, err := a.ReplaceSigningKey(ctx, orgID, "apt", SigningKeyChange{Algorithm: "rsa4096", TransitionDays: 30})
	if err != nil || len(keys) != 2 || keys[1].Fingerprint != first[0].Fingerprint || keys[1].RetiresAt == nil {
		t.Fatalf("a periodic rotation = %+v, %v; want the new key, then the old one retiring", keys, err)
	}
	if left := time.Until(*keys[1].RetiresAt); left < 29*24*time.Hour {
		t.Errorf("the old key retires in %v, want 30 days", left)
	}
	keys, err = a.ReplaceSigningKey(ctx, orgID, "apt", SigningKeyChange{})
	if err != nil || len(keys) != 1 || keys[0].RetiresAt != nil || strings.EqualFold(keys[0].Fingerprint, first[0].Fingerprint) {
		t.Errorf("an immediate replacement = %+v, %v; want one new key", keys, err)
	}
	for name, c := range map[string]struct {
		repo   string
		change SigningKeyChange
		want   error
	}{
		"a transition too long": {"apt", SigningKeyChange{TransitionDays: MaxTransitionDays + 1}, ErrInvalid},
		"a negative transition": {"apt", SigningKeyChange{TransitionDays: -1}, ErrInvalid},
		"a repository of none":  {"files", SigningKeyChange{}, ErrInvalid},
		"no such repository":    {"missing", SigningKeyChange{}, meta.ErrNotFound},
	} {
		if _, err := a.ReplaceSigningKey(ctx, orgID, c.repo, c.change); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestARepositoryLeftWithoutAKeyGetsOneByReplacingIt(t *testing.T) {
	a, orgID := newAdmin(t)
	ctx := context.Background()
	// As a crash between the creation of the repository and of its key would leave it.
	store, err := a.db.BlobStoreByName(ctx, orgID, "default")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := a.db.CreateRepository(ctx, meta.Repository{OrganizationID: orgID, Name: "apt", Format: "signed", Type: meta.Hosted, BlobStoreID: store.ID})
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := a.SigningKeys(ctx, repo); err != nil || len(keys) != 0 {
		t.Fatalf("keys = %+v, %v; want none", keys, err)
	}
	keys, err := a.ReplaceSigningKey(ctx, orgID, "apt", SigningKeyChange{})
	if err != nil || len(keys) != 1 || keys[0].RetiresAt != nil {
		t.Errorf("keys after the replacement = %+v, %v; want one current key", keys, err)
	}
}

func TestAFormatWhoseClientsVerifyNoAlgorithmGetsNoKey(t *testing.T) {
	repo := meta.Repository{Name: "a", Format: "none", Type: meta.Hosted}
	if _, err := signingKey(repo, "", "", nil); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "verify no signing key") {
		t.Errorf("a key with no algorithm allowed = %v, want ErrInvalid", err)
	}
	if _, err := signingKey(repo, "", "ed25519", []signing.Algorithm{signing.RSA4096}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "of rsa4096 only") {
		t.Errorf("an algorithm not allowed = %v, want ErrInvalid naming rsa4096", err)
	}
}
