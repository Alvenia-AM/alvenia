// SPDX-License-Identifier: EUPL-1.2

package api_test

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/tlstest"
)

func TestAProxysCredentialsAreWrittenNeverReadAndItsOutagesListed(t *testing.T) {
	env := newEnv(t)
	repos := "/api/v1beta/organizations/default/repositories"
	body := call(t, env, http.MethodPost, repos, `{"name": "mirror", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/",
		"not_found_cache_seconds": 120, "remote_auth": {"type": "basic", "username": "ci", "password": "s3cret"}}`, http.StatusCreated)
	var proxy struct {
		NotFoundCacheSeconds int    `json:"not_found_cache_seconds"`
		RemoteAuthType       string `json:"remote_auth_type"`
	}
	read := func(body string) {
		t.Helper()
		if strings.Contains(body, "s3cret") || strings.Contains(body, "t0ken") {
			t.Fatalf("a secret was read back: %s", body)
		}
		proxy.NotFoundCacheSeconds, proxy.RemoteAuthType = 0, ""
		if err := json.Unmarshal([]byte(body), &proxy); err != nil {
			t.Fatal(err)
		}
	}
	if read(body); proxy.NotFoundCacheSeconds != 120 || proxy.RemoteAuthType != "basic" {
		t.Errorf("created proxy = %s", body)
	}
	body = call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/"}`, http.StatusOK)
	if read(body); proxy.NotFoundCacheSeconds != 3600 || proxy.RemoteAuthType != "basic" {
		t.Errorf("proxy updated without credentials = %s, want them kept and the default not-found cache", body)
	}
	body = call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/", "remote_auth": {"type": "bearer", "token": "t0ken"}}`, http.StatusOK)
	if read(body); proxy.RemoteAuthType != "bearer" {
		t.Errorf("proxy with a token = %s", body)
	}
	body = call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/", "remote_auth": {"type": "none"}}`, http.StatusOK)
	if read(body); proxy.RemoteAuthType != "" {
		t.Errorf("proxy without credentials = %s", body)
	}
	call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/", "remote_auth": {"type": "basic", "username": "ci"}}`, http.StatusBadRequest)
	call(t, env, http.MethodPost, repos, `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default", "remote_auth": {"type": "bearer", "token": "t"}}`, http.StatusBadRequest)

	if body = call(t, env, http.MethodGet, repos+"/mirror/outages", "", http.StatusOK); strings.TrimSpace(body) != "[]" {
		t.Errorf("outages of a remote never blocked = %s", body)
	}
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.DB.StartOutage(t.Context(), repo.ID, 3, "remote answered 503 Service Unavailable", time.Minute); err != nil {
		t.Fatal(err)
	}
	var outages []struct {
		EndedAt   *time.Time `json:"ended_at"`
		Failures  int        `json:"failures"`
		LastError string     `json:"last_error"`
	}
	if err := json.Unmarshal([]byte(call(t, env, http.MethodGet, repos+"/mirror/outages", "", http.StatusOK)), &outages); err != nil {
		t.Fatal(err)
	}
	if len(outages) != 1 || outages[0].EndedAt != nil || outages[0].Failures != 3 || !strings.Contains(outages[0].LastError, "503") {
		t.Errorf("outages = %+v, want the one that lasts", outages)
	}
	call(t, env, http.MethodGet, repos+"/missing/outages", "", http.StatusNotFound)
}

func TestAProxysClientCertificateIsDescribedNeverItsKey(t *testing.T) {
	env := newEnv(t)
	ca := tlstest.NewAuthority(t)
	chain, key := ca.Issue(t, "ci", x509.ExtKeyUsageClientAuth, time.Now().Add(time.Hour))
	set, err := json.Marshal(map[string]any{"name": "mirror", "format": "raw", "type": "proxy", "blob_store": "default", "remote_url": "https://example.org/",
		"remote_certificate": map[string]string{"certificate": chain, "private_key": key}})
	if err != nil {
		t.Fatal(err)
	}
	repos := "/api/v1beta/organizations/default/repositories"
	body := call(t, env, http.MethodPost, repos, string(set), http.StatusCreated)
	var proxy struct {
		RemoteCertificate *struct {
			Subject     string `json:"subject"`
			Fingerprint string `json:"fingerprint"`
		} `json:"remote_certificate"`
	}
	if err := json.Unmarshal([]byte(body), &proxy); err != nil || proxy.RemoteCertificate == nil || proxy.RemoteCertificate.Subject != "CN=ci" || len(proxy.RemoteCertificate.Fingerprint) != 64 {
		t.Errorf("created proxy = %s", body)
	}
	if strings.Contains(body, "PRIVATE KEY") {
		t.Errorf("the private key was read back: %s", body)
	}
	body = call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/"}`, http.StatusOK)
	if !strings.Contains(body, `"remote_certificate"`) {
		t.Errorf("proxy updated without a certificate = %s, want it kept", body)
	}
	body = call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/", "remote_certificate": {"remove": true}}`, http.StatusOK)
	if strings.Contains(body, `"remote_certificate"`) {
		t.Errorf("proxy after removing its certificate = %s", body)
	}
	call(t, env, http.MethodPut, repos+"/mirror", `{"type": "proxy", "remote_url": "https://example.org/", "remote_certificate": {"certificate": "x", "private_key": "y"}}`, http.StatusBadRequest)
}
