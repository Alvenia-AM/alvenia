// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"crypto/x509"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/tlstest"
)

func TestAProxyPageSetsItsCredentialsAndNotFoundCacheAndShowsItsOutages(t *testing.T) {
	env := newEnv(t)
	proxy := url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"},
		"not_found_cache": {"10"}, "not_found_cache_unit": {"minutes"}, "remote_auth": {"basic"}, "remote_username": {"ci"}, "remote_password": {"s3cret"}}
	redirected(t, post(t, env, "/admin/default/repositories", proxy), "/admin/default/repositories/mirror", "created")
	repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror")
	if err != nil || repo.NotFoundCache != 10*time.Minute || repo.RemoteAuth != meta.RemoteBasic {
		t.Fatalf("created = %+v, %v", repo, err)
	}
	if err := env.DB.StartOutage(t.Context(), repo.ID, 3, "remote answered 503 Service Unavailable", time.Minute); err != nil {
		t.Fatal(err)
	}
	page := get(t, env, "/admin/default/repositories/mirror")
	for _, want := range []string{`<option value="keep" selected>Keep the current ones (basic)</option>`, `name="not_found_cache" type="number" min="0" value="10"`, "Blocked, tried again at", "503 Service Unavailable"} {
		if !strings.Contains(page, want) {
			t.Errorf("proxy page lacks %q", want)
		}
	}
	if strings.Contains(page, "s3cret") {
		t.Error("the proxy page shows the password")
	}

	settings := url.Values{"remote_url": {"https://example.org/"}, "remote_auth": {"keep"}, "remote_password": {"ignored"}}
	redirected(t, post(t, env, "/admin/default/repositories/mirror", settings), "/admin/default/repositories/mirror", "saved")
	if c, err := env.DB.RemoteCredentials(t.Context(), repo); err != nil || c.Password != "s3cret" {
		t.Errorf("credentials kept = %+v, %v", c, err)
	}
	settings.Set("remote_auth", "none")
	redirected(t, post(t, env, "/admin/default/repositories/mirror", settings), "/admin/default/repositories/mirror", "saved")
	if repo, err = env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror"); err != nil || repo.RemoteAuth != "" || repo.NotFoundCache != time.Hour {
		t.Errorf("after removing the credentials = %+v, %v; want none, and the default not-found cache for an empty field", repo, err)
	}
	settings.Set("remote_auth", "bearer")
	if r := post(t, env, "/admin/default/repositories/mirror", settings); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "token") {
		t.Errorf("token credentials without a token = %d", r.Status)
	}
	if page := get(t, env, "/admin/default/create/repository?format=raw&type=proxy"); !strings.Contains(page, `name="not_found_cache" type="number" min="0" value="1"`) || strings.Contains(page, `value="keep"`) {
		t.Error("the proxy step does not offer the not-found cache, an hour by default, and credentials to set")
	}
}

func TestAProxyPageSetsDescribesAndRemovesItsClientCertificate(t *testing.T) {
	env := newEnv(t)
	ca := tlstest.NewAuthority(t)
	chain, key := ca.Issue(t, "ci", x509.ExtKeyUsageClientAuth, time.Now().Add(48*time.Hour))
	proxy := url.Values{"name": {"mirror"}, "format": {"raw"}, "type": {"proxy"}, "blob_store": {"default"}, "remote_url": {"https://example.org/"},
		"remote_certificate": {chain}, "remote_certificate_key": {key}}
	redirected(t, post(t, env, "/admin/default/repositories", proxy), "/admin/default/repositories/mirror", "created")
	page := get(t, env, "/admin/default/repositories/mirror")
	if !strings.Contains(page, "Presents CN=ci, expiring") || !strings.Contains(page, `name="remove_remote_certificate"`) {
		t.Error("the proxy page does not describe its certificate nor offer to remove it")
	}
	if strings.Contains(page, "PRIVATE KEY-----\n") {
		t.Error("the proxy page shows the private key")
	}
	settings := url.Values{"remote_url": {"https://example.org/"}}
	redirected(t, post(t, env, "/admin/default/repositories/mirror", settings), "/admin/default/repositories/mirror", "saved")
	if repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror"); err != nil || repo.RemoteCertificate == nil {
		t.Errorf("certificate after a save without one = %v, %v; want it kept", repo.RemoteCertificate, err)
	}
	settings.Set("remove_remote_certificate", "on")
	redirected(t, post(t, env, "/admin/default/repositories/mirror", settings), "/admin/default/repositories/mirror", "saved")
	if repo, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "mirror"); err != nil || repo.RemoteCertificate != nil {
		t.Errorf("certificate after its removal = %v, %v", repo.RemoteCertificate, err)
	}
	settings = url.Values{"remote_url": {"https://example.org/"}, "remote_certificate": {chain}}
	if r := post(t, env, "/admin/default/repositories/mirror", settings); r.Status != http.StatusBadRequest {
		t.Errorf("a certificate without its key = %d, want 400", r.Status)
	}
}
