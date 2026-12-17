// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/tlstest"
)

func TestAProxyTakesAClientCertificateThatPairsIsValidAndAuthenticatesAClient(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	ca := tlstest.NewAuthority(t)
	expires := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
	chain, key := ca.Issue(t, "ci", x509.ExtKeyUsageClientAuth, expires)
	created, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "mirror", Format: "raw", Type: "proxy", BlobStore: "default",
		RemoteURL: "https://example.org/", RemoteCertificate: &CertificateChange{Chain: chain, PrivateKey: key}})
	if c := created.RemoteCertificate; err != nil || c == nil || c.Subject != "CN=ci" || !c.NotAfter.Equal(expires) || len(c.Fingerprint) != 64 {
		t.Fatalf("created = %+v, %v; want the certificate described", created.RemoteCertificate, err)
	}
	settings := RepositorySettings{Type: "proxy", RemoteURL: "https://example.org/"}
	if kept, err := a.UpdateRepository(ctx, org, "mirror", settings); err != nil || kept.RemoteCertificate == nil {
		t.Errorf("updated without a certificate = %+v, %v; want it kept", kept.RemoteCertificate, err)
	}
	if c, err := a.db.ClientCertificate(ctx, created); err != nil || c.PrivateKey != key || c.Chain != chain {
		t.Errorf("stored certificate = %v", err)
	}
	settings.RemoteCertificate = &CertificateChange{Remove: true}
	if removed, err := a.UpdateRepository(ctx, org, "mirror", settings); err != nil || removed.RemoteCertificate != nil {
		t.Errorf("removed = %+v, %v", removed.RemoteCertificate, err)
	}

	_, otherKey := ca.Issue(t, "other", x509.ExtKeyUsageClientAuth, expires)
	expired, expiredKey := ca.Issue(t, "old", x509.ExtKeyUsageClientAuth, time.Now().Add(-time.Hour))
	server, serverKey := ca.Issue(t, "server", x509.ExtKeyUsageServerAuth, expires)
	for name, c := range map[string]struct {
		kind   string
		change CertificateChange
	}{
		"a key of another certificate": {"proxy", CertificateChange{Chain: chain, PrivateKey: otherKey}},
		"an expired certificate":       {"proxy", CertificateChange{Chain: expired, PrivateKey: expiredKey}},
		"a server certificate":         {"proxy", CertificateChange{Chain: server, PrivateKey: serverKey}},
		"no PEM":                       {"proxy", CertificateChange{Chain: "chain", PrivateKey: "key"}},
		"a removal with a certificate": {"proxy", CertificateChange{Chain: chain, PrivateKey: key, Remove: true}},
		"a hosted repository's":        {"hosted", CertificateChange{Chain: chain, PrivateKey: key}},
	} {
		spec := RepositorySpec{OrganizationID: org, Name: "refused", Format: "raw", Type: c.kind, BlobStore: "default", RemoteCertificate: &c.change}
		if c.kind == "proxy" {
			spec.RemoteURL = "https://example.org/"
		}
		if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := a.db.RepositoryByName(ctx, org, "refused"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("a refused certificate left its repository created: %v", err)
	}
}
