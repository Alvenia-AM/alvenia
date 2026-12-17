// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestRemoteCredentialsAreSealedReplacedAndRemoved(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "central", Format: "maven2", Type: Proxy, BlobStoreID: bs.ID,
		RemoteURL: "https://repo.example.org/", NotFoundCache: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RemoteCredentials(ctx, repo); !errors.Is(err, ErrNotFound) {
		t.Errorf("credentials of a proxy that sends none = %v, want ErrNotFound", err)
	}
	// A password may hold colons, unlike a Basic username.
	basic := RemoteCredentials{Type: RemoteBasic, Username: "ci", Password: "a:b:c"}
	if err := db.SetRemoteCredentials(ctx, repo, &basic); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := db.pool.QueryRow(ctx, `SELECT credentials_sealed FROM remote_credentials`).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte(basic.Password)) {
		t.Errorf("the stored credentials hold the password in clear: %v", err)
	}
	if c, err := db.RemoteCredentials(ctx, repo); err != nil || c != basic {
		t.Errorf("credentials = %+v, %v", c, err)
	}
	if err := db.SetRemoteCredentials(ctx, repo, &RemoteCredentials{Type: RemoteBasic, Username: "c:i", Password: "x"}); err == nil {
		t.Error("a Basic username with a colon was stored, which would open as another")
	}
	read, err := db.RepositoryByName(ctx, orgID, "central")
	if err != nil || read.RemoteAuth != RemoteBasic || read.NotFoundCache != 5*time.Minute {
		t.Errorf("repository read = %+v, %v; want its credentials' type and its not-found cache", read, err)
	}
	if err := db.SetRemoteCredentials(ctx, repo, &RemoteCredentials{Type: RemoteBearer, Token: "t0ken"}); err != nil {
		t.Fatal(err)
	}
	if c, err := db.RemoteCredentials(ctx, repo); err != nil || c != (RemoteCredentials{Type: RemoteBearer, Token: "t0ken"}) {
		t.Errorf("replaced credentials = %+v, %v", c, err)
	}
	if err := db.SetRemoteCredentials(ctx, repo, nil); err != nil {
		t.Fatal(err)
	}
	if read, err := db.RepositoryByName(ctx, orgID, "central"); err != nil || read.RemoteAuth != "" {
		t.Errorf("repository after its credentials are removed = %+v, %v", read, err)
	}
}

func TestAnOutageIsOpenedOnceRetriedByOneCallerAndKept(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "central", Format: "maven2", Type: Proxy, BlobStoreID: bs.ID, RemoteURL: "https://repo.example.org/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.OpenOutage(ctx, repo.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("outage of a remote never blocked = %v, want ErrNotFound", err)
	}
	for _, failure := range []string{"first instance", "second instance"} {
		if err := db.StartOutage(ctx, repo.ID, 3, failure, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	o, err := db.OpenOutage(ctx, repo.ID)
	if err != nil || o.LastError != "first instance" || o.Failures != 3 || o.EndedAt != nil {
		t.Fatalf("open outage = %+v, %v; want the first instance's", o, err)
	}
	if claimed, err := db.ClaimRetry(ctx, o.ID, time.Minute); err != nil || claimed {
		t.Errorf("a retry before its time = %v, %v; want refused", claimed, err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE remote_outages SET retry_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	claims := 0
	for range 2 {
		claimed, err := db.ClaimRetry(ctx, o.ID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if claimed {
			claims++
		}
	}
	if claims != 1 {
		t.Errorf("%d callers retried the remote, want one", claims)
	}
	if err := db.FailRetry(ctx, o.ID, "still down"); err != nil {
		t.Fatal(err)
	}
	if o, err = db.OpenOutage(ctx, repo.ID); err != nil || o.Failures != 4 || o.LastError != "still down" || time.Until(o.RetryAt) < 50*time.Second {
		t.Errorf("outage after a failed retry = %+v, %v", o, err)
	}
	if err := db.EndOutage(ctx, repo.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OpenOutage(ctx, repo.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("outage after the remote answered = %v, want none open", err)
	}
	if err := db.StartOutage(ctx, repo.ID, 3, "down again", time.Hour); err != nil {
		t.Fatal(err)
	}
	history, err := db.Outages(ctx, repo.ID, 10)
	if err != nil || len(history) != 2 || history[0].EndedAt != nil || history[1].EndedAt == nil || history[1].LastError != "still down" {
		t.Errorf("history = %+v, %v; want the open outage first, then the ended one", history, err)
	}
}

func TestAClientCertificateKeepsItsKeySealedAndIsDescribedWithItsRepository(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	repo, err := db.CreateRepository(ctx, Repository{OrganizationID: orgID, Name: "mtls", Format: "maven2", Type: Proxy, BlobStoreID: bs.ID, RemoteURL: "https://repo.example.org/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClientCertificate(ctx, repo); !errors.Is(err, ErrNotFound) {
		t.Errorf("certificate of a proxy without one = %v, want ErrNotFound", err)
	}
	expires := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	cert := ClientCertificate{CertificateInfo: CertificateInfo{Subject: "CN=ci", NotAfter: expires, Fingerprint: "0f"}, Chain: "-----BEGIN CERTIFICATE-----", PrivateKey: "-----BEGIN PRIVATE KEY-----"}
	if err := db.SetClientCertificate(ctx, repo, &cert); err != nil {
		t.Fatal(err)
	}
	var sealed []byte
	if err := db.pool.QueryRow(ctx, `SELECT key_sealed FROM remote_certificates`).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte("PRIVATE KEY")) {
		t.Errorf("the private key is stored in clear: %v", err)
	}
	if c, err := db.ClientCertificate(ctx, repo); err != nil || c.Chain != cert.Chain || c.PrivateKey != cert.PrivateKey || !c.NotAfter.Equal(expires) {
		t.Errorf("certificate = %+v, %v", c, err)
	}
	read, err := db.RepositoryByName(ctx, orgID, "mtls")
	if err != nil || read.RemoteCertificate == nil || read.RemoteCertificate.Subject != "CN=ci" || read.RemoteCertificate.Fingerprint != "0f" || !read.RemoteCertificate.NotAfter.Equal(expires) {
		t.Errorf("repository read = %+v, %v; want its certificate described", read.RemoteCertificate, err)
	}
	if err := db.SetClientCertificate(ctx, repo, nil); err != nil {
		t.Fatal(err)
	}
	if read, err := db.RepositoryByName(ctx, orgID, "mtls"); err != nil || read.RemoteCertificate != nil {
		t.Errorf("repository after its certificate is removed = %+v, %v", read.RemoteCertificate, err)
	}
}
