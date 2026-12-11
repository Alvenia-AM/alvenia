// SPDX-License-Identifier: EUPL-1.2

package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// signer stands for a format that signs (APT, Yum, Terraform) under a name the contract lists; it serves its
// repository's public key and nothing else.
type signer struct{}

func (signer) Name() string {
	return "helm"
}

func (signer) Mutable(string) bool {
	return false
}

func (signer) SignsIndexes() {}

func (signer) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/public.key" {
			svc.ServePublicKey(w, r, repo)
			return
		}
		http.NotFound(w, r)
	})
}

func TestARepositoryThatSignsShowsItsKeysAndChangesThem(t *testing.T) {
	env := coretest.New(t, raw.Format{}, signer{})
	repos := "/api/v1beta/organizations/default/repositories"
	var created struct {
		SigningKeys []struct {
			Fingerprint string  `json:"fingerprint"`
			RetiresAt   *string `json:"retires_at"`
		} `json:"signing_keys"`
	}
	body := call(t, env, http.MethodPost, repos, `{"name": "apt", "format": "helm", "type": "hosted", "blob_store": "default", "signing_algorithm": "ed25519"}`, http.StatusCreated)
	if err := json.Unmarshal([]byte(body), &created); err != nil || len(created.SigningKeys) != 1 || len(created.SigningKeys[0].Fingerprint) != 40 {
		t.Fatalf("created = %s, %v; want one key", body, err)
	}
	if strings.Contains(body, "PRIVATE") {
		t.Fatal("a private key in an answer")
	}
	public := env.Do(t, http.MethodGet, "/repository/default/apt/public.key", nil, nil)
	if public.Status != http.StatusOK || strings.Count(public.Body, "BEGIN PGP PUBLIC KEY BLOCK") != 1 || public.Header.Get("Content-Type") != "application/pgp-keys" {
		t.Errorf("public.key = %d %s", public.Status, public.Body)
	}
	if head := env.Do(t, http.MethodHead, "/repository/default/apt/public.key", nil, nil); head.Status != http.StatusOK || head.Body != "" || head.Header.Get("Content-Type") != "application/pgp-keys" {
		t.Errorf("HEAD public.key = %d %q", head.Status, head.Body)
	}
	call(t, env, http.MethodPost, repos, `{"name": "apt-proxy", "format": "helm", "type": "proxy", "blob_store": "default", "remote_url": "https://deb.example/"}`, http.StatusCreated)
	if none := env.Do(t, http.MethodGet, "/repository/default/apt-proxy/public.key", nil, nil); none.Status != http.StatusNotFound {
		t.Errorf("public.key of a proxy, which keeps no key = %d, want 404", none.Status)
	}
	keys := call(t, env, http.MethodPost, repos+"/apt/signing-keys", `{"signing_algorithm": "rsa4096", "transition_days": 30}`, http.StatusCreated)
	var changed []struct {
		Fingerprint string  `json:"fingerprint"`
		RetiresAt   *string `json:"retires_at"`
	}
	if err := json.Unmarshal([]byte(keys), &changed); err != nil || len(changed) != 2 || changed[1].Fingerprint != created.SigningKeys[0].Fingerprint || changed[1].RetiresAt == nil {
		t.Errorf("keys after a rotation = %s, %v; want the new one, then the old one retiring", keys, err)
	}
	// During the transition clients import both keys.
	if public := env.Do(t, http.MethodGet, "/repository/default/apt/public.key", nil, nil); strings.Count(public.Body, "BEGIN PGP PUBLIC KEY BLOCK") != 2 {
		t.Errorf("public.key in a transition = %s, want both keys", public.Body)
	}
	if list := call(t, env, http.MethodGet, repos, "", http.StatusOK); !strings.Contains(list, changed[0].Fingerprint) || !strings.Contains(list, changed[1].Fingerprint) {
		t.Errorf("the list misses the keys: %s", list)
	}
	if r := env.Do(t, http.MethodPost, repos+"/apt/signing-keys", strings.NewReader(`{"signing_key": "x", "signing_algorithm": "rsa4096"}`), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a key both provided and generated = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/nowhere/repositories/apt/signing-keys", strings.NewReader(`{}`), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusNotFound {
		t.Errorf("a new key in an organization that does not exist = %d, want 404", r.Status)
	}
	call(t, env, http.MethodPost, repos, `{"name": "files", "format": "raw", "type": "hosted", "blob_store": "default"}`, http.StatusCreated)
	if r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories/files/signing-keys", strings.NewReader(`{}`), http.Header{"Content-Type": {"application/json"}}); r.Status != http.StatusBadRequest {
		t.Errorf("a new key for a repository that signs nothing = %d, want 400", r.Status)
	}
	if body := call(t, env, http.MethodGet, repos+"/files", "", http.StatusOK); strings.Contains(body, "signing_keys") {
		t.Errorf("a repository that signs nothing shows keys: %s", body)
	}
}
