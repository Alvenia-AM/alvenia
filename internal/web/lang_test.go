// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
)

func TestThePagesSpeakTheLanguageOfTheBrowserUntilOneIsChosen(t *testing.T) {
	env := newEnv(t)
	french := http.Header{"Accept-Language": {"fr-FR,fr;q=0.9,en;q=0.8"}}
	if page := getWith(t, env, "/", french); !strings.Contains(page, `<html lang="fr">`) || !strings.Contains(page, "Dépôts") {
		t.Error("a French browser does not get the pages in French")
	}
	if page := get(t, env, "/"); !strings.Contains(page, `<html lang="en">`) || !strings.Contains(page, ">Repositories<") {
		t.Error("a browser asking for no language does not get English")
	}
	german := http.Header{"Accept-Language": {"de-DE,de;q=0.9"}}
	if page := getWith(t, env, "/", german); !strings.Contains(page, `<html lang="en">`) {
		t.Error("a language Alvenia does not speak does not fall back to English")
	}

	// The selector keeps the choice on the account, which then wins over the browser.
	chosen := post(t, env, "/language", url.Values{"lang": {"fr"}, "next": {"/search"}})
	if chosen.Status != http.StatusSeeOther || chosen.Header.Get("Location") != "/search" || !strings.Contains(chosen.Header.Get("Set-Cookie"), "alvenia_lang=fr") {
		t.Fatalf("choosing French = %d to %q, cookie %q", chosen.Status, chosen.Header.Get("Location"), chosen.Header.Get("Set-Cookie"))
	}
	english := http.Header{"Accept-Language": {"en-GB"}}
	if page := getWith(t, env, "/", english); !strings.Contains(page, `<html lang="fr">`) {
		t.Error("the language chosen on the account does not win over the browser's")
	}
	if user, err := env.Auth.UserByName(t.Context(), "admin"); err != nil {
		t.Fatal(err)
	} else if p, err := env.Auth.Authenticate(basic(t, "admin", coretest.AdminPassword)); err != nil || p.Locale != "fr" || p.UserID != user.UserID {
		t.Errorf("the account's language = %+v, %v; want fr", p, err)
	}

	// Without an account, the cookie keeps the choice.
	env.User = ""
	cookie := http.Header{"Cookie": {"alvenia_lang=fr"}, "Accept-Language": {"en"}}
	if page := getWith(t, env, "/", cookie); !strings.Contains(page, `<html lang="fr">`) {
		t.Error("the language kept in the cookie does not win over the browser's")
	}
	if r := post(t, env, "/language", url.Values{"lang": {"xx"}}); r.Status != http.StatusBadRequest {
		t.Errorf("an unknown language = %d, want 400", r.Status)
	}
}

// basic is a request authenticated by a username and a password, as a browser sends one.
func basic(
	t *testing.T,
	username string,
	password string,
) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth(username, password)
	return r
}

// TestEveryPageRendersInFrench renders each page in French, the forms of each repository type and a refused
// form included: a message French says wrongly, or a value it names that English does not pass, fails the page.
func TestEveryPageRendersInFrench(t *testing.T) {
	env := newEnv(t)
	french := http.Header{"Accept-Language": {"fr"}}
	pages := []string{
		"/", "/search?q=lib", "/guide", "/tokens", "/browse/default/public/", "/browse/default/public/org/lib/", "/browse/default/public/readme.txt", "/login",
		"/admin/default/repositories", "/admin/default/repositories/private", "/admin/default/repositories/all",
		"/admin/default/create/repository", "/admin/default/create/repository?format=raw",
		"/admin/default/create/repository?format=raw&type=hosted", "/admin/default/create/repository?format=raw&type=proxy",
		"/admin/default/create/repository?format=raw&type=group",
		"/admin/default/members", "/admin/default/blob-stores", "/admin/default/create/blob-store", "/admin/default/blob-stores/default",
		"/platform/organizations", "/platform/users", "/platform/create/user", "/platform/users/admin",
	}
	for _, p := range pages {
		if page := getWith(t, env, p, french); !strings.Contains(page, `<html lang="fr">`) {
			t.Errorf("%s is not in French", p)
		}
	}
	if r := env.Do(t, http.MethodGet, "/admin/default/repositories/missing", nil, french); r.Status != http.StatusNotFound || !strings.Contains(r.Body, `<html lang="fr">`) {
		t.Errorf("the page of a missing address = %d, not in French", r.Status)
	}
	refused := env.Do(t, http.MethodPost, "/admin/default/repositories", strings.NewReader(url.Values{"name": {"Bad Name"}, "format": {"raw"}, "type": {"hosted"}, "blob_store": {"default"}}.Encode()),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept-Language": {"fr"}})
	if refused.Status != http.StatusBadRequest || strings.Contains(refused.Body, "must match") || !strings.Contains(refused.Body, "Bad Name") {
		t.Errorf("a refused form in French = %d, its reason not in French", refused.Status)
	}
}
