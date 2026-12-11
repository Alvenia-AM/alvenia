// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// signedFormat stands for a format that signs its indexes (APT, Yum, Terraform).
type signedFormat struct {
	raw.Format
}

func (signedFormat) Name() string {
	return "signed"
}

func (signedFormat) SignsIndexes() {}

func TestASigningKeyIsChosenAtCreationAndReplacedFromTheRepositoryPage(t *testing.T) {
	env := coretest.New(t, raw.Format{}, signedFormat{})
	if page := get(t, env, "/admin/default/create/repository?format=signed&type=hosted"); !strings.Contains(page, `name="signing_algorithm"`) || !strings.Contains(page, "GnuPG 2.1") {
		t.Error("the form of a repository that signs offers no key, or says nothing of Ed25519's limits")
	}
	for _, typ := range []string{"proxy"} {
		if page := get(t, env, "/admin/default/create/repository?format=signed&type="+typ); strings.Contains(page, `name="signing_algorithm"`) {
			t.Errorf("a %s, which signs nothing, is offered a key", typ)
		}
	}
	if page := get(t, env, "/admin/default/create/repository?format=raw&type=hosted"); strings.Contains(page, `name="signing_algorithm"`) {
		t.Error("a raw repository, which signs nothing, is offered a key")
	}
	own, err := signing.Generate(signing.RSA4096, "acme")
	if err != nil {
		t.Fatal(err)
	}
	private, _ := own.Private()
	// A refused form keeps the algorithm chosen and never shows the private key back.
	refused := post(t, env, "/admin/default/repositories", url.Values{"name": {"Bad Name"}, "format": {"signed"}, "type": {"hosted"}, "blob_store": {"default"}, "signing_algorithm": {"rsa4096"}})
	if refused.Status != http.StatusBadRequest || !strings.Contains(refused.Body, `value="rsa4096" selected`) {
		t.Errorf("a refused form = %d, does not keep RSA 4096 chosen", refused.Status)
	}
	body := strings.Split(private, "\n")[3]
	if refused := post(t, env, "/admin/default/repositories", url.Values{"name": {"Bad Name"}, "format": {"signed"}, "type": {"hosted"}, "blob_store": {"default"}, "signing_key": {private}}); refused.Status != http.StatusBadRequest || strings.Contains(refused.Body, body) {
		t.Errorf("a refused form = %d, or shows the private key back", refused.Status)
	}
	redirected(t, post(t, env, "/admin/default/repositories", url.Values{"name": {"apt"}, "format": {"signed"}, "type": {"hosted"}, "blob_store": {"default"}, "signing_key": {private}, "signing_algorithm": {"ed25519"}}),
		"/admin/default/repositories/apt", "created")
	page := get(t, env, "/admin/default/repositories/apt")
	if !strings.Contains(page, own.Fingerprint()) || !strings.Contains(page, "/repository/default/apt/public.key") {
		t.Fatal("the page shows neither the key provided nor where clients import it")
	}
	if strings.Contains(page, "PRIVATE KEY BLOCK-----\n") {
		t.Fatal("the page shows the private key")
	}
	cookie := redirected(t, post(t, env, "/admin/default/repositories/apt/signing-keys", url.Values{"signing_algorithm": {"ed25519"}, "transition_days": {"30"}}),
		"/admin/default/repositories/apt", "signing")
	page = getWith(t, env, "/admin/default/repositories/apt", cookie)
	if !strings.Contains(page, "Signing key replaced.") || !strings.Contains(page, own.Fingerprint()) || !strings.Contains(page, "Retires") {
		t.Error("after a rotation, the page does not show the old key retiring")
	}
	for name, values := range map[string]url.Values{
		"a transition that is no number": {"transition_days": {"soon"}},
		"a transition over a year":       {"transition_days": {"400"}},
		"a key that is no key":           {"signing_key": {"not a key"}},
	} {
		if r := post(t, env, "/admin/default/repositories/apt/signing-keys", values); r.Status != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, r.Status)
		}
	}
}

// rsaFormat stands for Alpine, whose clients verify RSA keys only.
type rsaFormat struct {
	signedFormat
}

func (rsaFormat) Name() string {
	return "rsaonly"
}

func (rsaFormat) SigningAlgorithms() []signing.Algorithm {
	return []signing.Algorithm{signing.RSA4096}
}

func TestTheKeyAlgorithmsOfferedAreThoseTheFormatsClientsVerify(t *testing.T) {
	env := coretest.New(t, raw.Format{}, signedFormat{}, rsaFormat{})
	page := get(t, env, "/admin/default/create/repository?format=rsaonly&type=hosted")
	if !strings.Contains(page, `value="rsa4096"`) || strings.Contains(page, `value="ed25519"`) {
		t.Errorf("the creation form of an RSA-only format offers:\n%s", page)
	}
	if page := get(t, env, "/admin/default/create/repository?format=signed&type=hosted"); !strings.Contains(page, `value="ed25519"`) || !strings.Contains(page, `value="rsa4096"`) {
		t.Error("the creation form of a format verifying both does not offer both")
	}
}
