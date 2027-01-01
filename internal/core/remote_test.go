// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/tlstest"
)

func TestAProxyRemembersAPathItsRemoteLacksForItsNotFoundCache(t *testing.T) {
	f := newFixture(t)
	rm := newRemote(t, map[string]string{})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL, NotFoundCache: time.Hour, MetadataMaxAge: time.Minute})
	ask := func(path string) {
		t.Helper()
		if _, err := f.get(t, proxy, path); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get %s = %v, want ErrNotFound", path, err)
		}
	}
	ask("missing.jar")
	ask("missing.jar")
	if n := rm.hits.Load(); n != 1 {
		t.Errorf("remote asked %d times for a path it lacks, want once within the not-found cache", n)
	}
	rm.set("missing.jar", "published since", 0)
	f.now = f.now.Add(time.Hour)
	got, err := f.get(t, proxy, "missing.jar")
	expect(t, got, err, "published since")

	// An index is remembered missing no longer than its max age, a minute here.
	ask("index.json")
	f.now = f.now.Add(2 * time.Minute)
	ask("index.json")
	if n := rm.hits.Load(); n != 4 {
		t.Errorf("remote asked %d times, want an index asked again after its max age", n)
	}

	none := f.repo(t, meta.Repository{Name: "no-cache", Type: meta.Proxy, RemoteURL: rm.srv.URL})
	for range 2 {
		if _, err := f.get(t, none, "absent.jar"); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if n := rm.hits.Load(); n != 6 {
		t.Errorf("remote asked %d times, want every request of a proxy with no not-found cache", n)
	}
}

func TestARemoteFailingInARowIsBlockedThenRetriedAndUnblocked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	rm := newRemote(t, map[string]string{"index.json": "cached", "lib.jar": "jar"})
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: rm.srv.URL})
	got, err := f.get(t, proxy, "index.json")
	expect(t, got, err, "cached")

	// A refusal of the remote is no outage.
	rm.set("lib.jar", "jar", http.StatusForbidden)
	for range blockAfter + 1 {
		if _, err := f.get(t, proxy, "lib.jar"); !errors.Is(err, ErrRemote) {
			t.Fatalf("Get = %v, want ErrRemote", err)
		}
	}
	if _, err := f.db.OpenOutage(ctx, proxy.ID); !errors.Is(err, meta.ErrNotFound) {
		t.Fatalf("a remote refusing a request was blocked: %v", err)
	}

	rm.set("lib.jar", "jar", http.StatusServiceUnavailable)
	for range blockAfter {
		if _, err := f.get(t, proxy, "lib.jar"); !errors.Is(err, ErrRemote) {
			t.Fatalf("Get = %v, want ErrRemote", err)
		}
	}
	o, err := f.db.OpenOutage(ctx, proxy.ID)
	if err != nil || o.Failures != blockAfter || !strings.Contains(o.LastError, "503") {
		t.Fatalf("outage = %+v, %v; want the remote blocked after %d failures", o, err, blockAfter)
	}
	hits := rm.hits.Load()
	if _, err := f.get(t, proxy, "lib.jar"); !errors.Is(err, ErrRemote) || !strings.Contains(err.Error(), "blocked") {
		t.Errorf("Get while blocked = %v, want ErrRemote naming the outage", err)
	}
	f.now = f.now.Add(48 * time.Hour)
	got, err = f.get(t, proxy, "index.json")
	expect(t, got, err, "cached")
	if n := rm.hits.Load(); n != hits {
		t.Errorf("remote asked %d times while blocked, want none", n-hits)
	}

	// Its retry due, one request of one instance asks it again; a failure keeps it blocked.
	if _, err := f.pool.Exec(ctx, `UPDATE remote_outages SET retry_at = now()`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.get(t, proxy, "lib.jar"); !errors.Is(err, ErrRemote) {
		t.Fatal(err)
	}
	if o, err = f.db.OpenOutage(ctx, proxy.ID); err != nil || o.Failures != blockAfter+1 || time.Until(o.RetryAt) < firstRetry {
		t.Errorf("outage after a failed retry = %+v, %v; want one more failure and a longer wait", o, err)
	}

	rm.set("lib.jar", "jar", 0)
	if _, err := f.pool.Exec(ctx, `UPDATE remote_outages SET retry_at = now()`); err != nil {
		t.Fatal(err)
	}
	got, err = f.get(t, proxy, "lib.jar")
	expect(t, got, err, "jar")
	if _, err := f.db.OpenOutage(ctx, proxy.ID); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("the remote answered and stays blocked: %v", err)
	}
	if history, err := f.db.Outages(ctx, proxy.ID, 10); err != nil || len(history) != 1 || history[0].EndedAt == nil {
		t.Errorf("history = %+v, %v; want the outage kept, ended", history, err)
	}
}

func TestACallerGivingUpNeverBlocksTheRemote(t *testing.T) {
	f := newFixture(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(slow.Close)
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: slow.URL})
	for range blockAfter - 1 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		resp, err := f.svc.Remote(ctx, proxy, http.MethodGet, slow.URL+"/a", nil)
		cancel()
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("a request its caller gave up on succeeded")
		}
	}
	// One failure of the remote itself is then the first of its row.
	resp, err := f.svc.Remote(context.Background(), proxy, http.MethodGet, slow.URL+"/down", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if _, err := f.db.OpenOutage(context.Background(), proxy.ID); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("outage after callers gave up then one failure = %v, want none", err)
	}
}

func TestTheSignatureOfAnAddressStaysOutOfTheErrors(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: down.URL})
	// Unreachable, the error names the address.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	resp, err := f.svc.Remote(ctx, proxy, http.MethodGet, gone.URL+"/xorb?X-Amz-Signature=secret", nil)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("an unreachable address answered")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error of an unreachable address = %v, want it without the signature", err)
	}
	if !strings.Contains(err.Error(), "/xorb") {
		t.Errorf("error of an unreachable address = %v, want it naming the address", err)
	}
	// Each 503 counts toward an outage; once the remote is blocked, a call gets the outage's error instead.
	for range blockAfter {
		answer, err := f.svc.Remote(ctx, proxy, http.MethodGet, down.URL+"/xorb?X-Amz-Signature=secret", nil)
		if err == nil {
			_ = answer.Body.Close()
		}
	}
	o, err := f.db.OpenOutage(ctx, proxy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(o.LastError, "secret") {
		t.Errorf("outage = %q, want it without the signature", o.LastError)
	}
	if !strings.Contains(o.LastError, "/xorb") {
		t.Errorf("outage = %q, want it naming the address", o.LastError)
	}
}

func TestRetryWaitsDoubleUpToTheirLongest(t *testing.T) {
	for failures, want := range map[int]time.Duration{blockAfter: firstRetry, blockAfter + 1: 2 * firstRetry, blockAfter + 4: 16 * firstRetry, blockAfter + 5: lastRetry, 1000: lastRetry} {
		if got := retryIn(failures); got != want {
			t.Errorf("retryIn(%d) = %v, want %v", failures, got, want)
		}
	}
}

func TestAProxySendsItsCredentialsToItsRemoteAndNoOtherHost(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	seen := map[string]string{}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["other"] = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write([]byte("elsewhere"))
	}))
	t.Cleanup(other.Close)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		if r.URL.Path == "/moved.jar" {
			http.Redirect(w, r, other.URL+"/moved.jar", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("here"))
	}))
	t.Cleanup(remote.Close)
	basic := f.repo(t, meta.Repository{Name: "basic", Type: meta.Proxy, RemoteURL: remote.URL})
	bearer := f.repo(t, meta.Repository{Name: "bearer", Type: meta.Proxy, RemoteURL: remote.URL + "/bearer"})
	ctx := context.Background()
	if err := f.db.SetRemoteCredentials(ctx, basic, &meta.RemoteCredentials{Type: meta.RemoteBasic, Username: "ci", Password: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetRemoteCredentials(ctx, bearer, &meta.RemoteCredentials{Type: meta.RemoteBearer, Token: "t0ken"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		repo meta.Repository
		path string
	}{{basic, "lib.jar"}, {basic, "moved.jar"}, {bearer, "lib.jar"}} {
		read, err := f.db.RepositoryByName(ctx, f.org, r.repo.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.get(t, read, r.path); err != nil {
			t.Fatalf("Get %s from %s = %v", r.path, r.repo.Name, err)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth("ci", "s3cret")
	want := map[string]string{"/lib.jar": req.Header.Get("Authorization"), "/moved.jar": req.Header.Get("Authorization"), "other": "", "/bearer/lib.jar": "Bearer t0ken"}
	mu.Lock()
	defer mu.Unlock()
	for path, auth := range want {
		if seen[path] != auth {
			t.Errorf("Authorization sent to %s = %q, want %q", path, seen[path], auth)
		}
	}
}

func TestAProxyPresentsItsClientCertificateToItsRemoteAndNoOtherHost(t *testing.T) {
	f := newFixture(t)
	ca := tlstest.NewAuthority(t)
	var presented atomic.Int32
	var seen atomic.Value
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) > 0 {
			presented.Add(1)
		}
		_, _ = w.Write([]byte("elsewhere"))
	}))
	other.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS12}
	other.StartTLS()
	t.Cleanup(other.Close)
	remote := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved.jar" {
			http.Redirect(w, r, other.URL+"/moved.jar", http.StatusFound)
			return
		}
		seen.Store(r.TLS.PeerCertificates[0].Subject.CommonName)
		_, _ = w.Write([]byte("remote"))
	}))
	remote.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS12}
	remote.StartTLS()
	t.Cleanup(remote.Close)
	// The client of the test servers trusts their certificate, as the proxy's trusts the system's.
	svc := NewService(f.db, &f.authz, remote.Client(), f.svc.logger, testFormat{})
	ctx := context.Background()
	proxy := f.repo(t, meta.Repository{Name: "mtls", Type: meta.Proxy, RemoteURL: remote.URL})
	if _, err := svc.Get(ctx, proxy, "lib.jar"); !errors.Is(err, ErrRemote) {
		t.Fatalf("Get without a certificate = %v, want the remote refusing the handshake", err)
	}
	chain, key := ca.Issue(t, "ci", x509.ExtKeyUsageClientAuth, time.Now().Add(time.Hour))
	pair, err := tls.X509KeyPair([]byte(chain), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	cert := meta.ClientCertificate{CertificateInfo: meta.CertificateInfo{Subject: leaf.Subject.String(), NotAfter: leaf.NotAfter, Fingerprint: "f1"}, Chain: chain, PrivateKey: key}
	if err := f.db.SetClientCertificate(ctx, proxy, &cert); err != nil {
		t.Fatal(err)
	}
	if proxy, err = f.db.RepositoryByName(ctx, f.org, "mtls"); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"lib.jar": "remote", "moved.jar": "elsewhere"} {
		c, err := svc.Get(ctx, proxy, path)
		if err != nil {
			t.Fatalf("Get %s = %v", path, err)
		}
		body, _ := io.ReadAll(c.Body)
		_ = c.Body.Close()
		if string(body) != want {
			t.Errorf("%s = %q, want %q", path, body, want)
		}
	}
	if name, _ := seen.Load().(string); name != "ci" {
		t.Errorf("the remote saw the certificate of %q, want the proxy's, ci", name)
	}
	if n := presented.Load(); n != 0 {
		t.Errorf("the certificate was presented %d times to a host other than the remote", n)
	}
}
