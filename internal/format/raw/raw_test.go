// SPDX-License-Identifier: EUPL-1.2

package raw

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestHostedRawLifecycle(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "files", Format: "raw", Type: meta.Hosted})

	if r := env.Do(t, http.MethodPut, "/repository/default/files/docs/readme.txt", strings.NewReader("hello"), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	r := env.Do(t, http.MethodGet, "/repository/default/files/docs/readme.txt", nil, nil)
	if r.Status != http.StatusOK || r.Body != "hello" {
		t.Errorf("GET = %d %q", r.Status, r.Body)
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want the type guessed from .txt", ct)
	}
	r = env.Do(t, http.MethodGet, "/repository/default/files/docs/readme.txt", nil, http.Header{"Range": {"bytes=1-3"}})
	if r.Status != http.StatusPartialContent || r.Body != "ell" {
		t.Errorf("GET range = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodDelete, "/repository/default/files/docs/readme.txt", nil, nil); r.Status != http.StatusNoContent {
		t.Errorf("DELETE = %d", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/files/docs/readme.txt", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET after DELETE = %d", r.Status)
	}
	if r := env.Do(t, http.MethodPost, "/repository/default/files/x", nil, nil); r.Status != http.StatusMethodNotAllowed || r.Header.Get("Allow") == "" {
		t.Errorf("POST = %d, Allow %q", r.Status, r.Header.Get("Allow"))
	}
}

func TestAnUploadPastTheRepositoryLimitIsRefusedAndNotStored(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "files", Format: "raw", Type: meta.Hosted, MaxUploadBytes: 10})
	if r := env.Do(t, http.MethodPut, "/repository/default/files/big", strings.NewReader("eleven byte"), nil); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("PUT of 11 bytes = %d %s, want 413", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/files/big", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET of the refused file = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodPut, "/repository/default/files/fits", strings.NewReader("ten bytes!"), nil); r.Status != http.StatusCreated {
		t.Errorf("PUT of 10 bytes = %d %s, want 201", r.Status, r.Body)
	}
}

func TestRawKeepsTheContentTypeTheClientSent(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "files", Format: "raw", Type: meta.Hosted})
	env.Do(t, http.MethodPut, "/repository/default/files/data.bin", strings.NewReader("{}"), http.Header{"Content-Type": {"application/json"}})
	if ct := env.Do(t, http.MethodGet, "/repository/default/files/data.bin", nil, nil).Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

func TestRawProxyAndGroup(t *testing.T) {
	remote := httptest.NewServer(http.FileServer(http.Dir("testdata")))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "local", Format: "raw", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "upstream", Format: "raw", Type: meta.Proxy, RemoteURL: remote.URL})
	env.Group(t, "all", "raw", hosted, proxy)
	env.Do(t, http.MethodPut, "/repository/default/local/mine.txt", strings.NewReader("mine"), nil)

	for path, want := range map[string]string{
		"/repository/default/upstream/remote.txt": "from the remote\n",
		"/repository/default/all/remote.txt":      "from the remote\n",
		"/repository/default/all/mine.txt":        "mine",
	} {
		if r := env.Do(t, http.MethodGet, path, nil, nil); r.Status != http.StatusOK || r.Body != want {
			t.Errorf("GET %s = %d %q, want %q", path, r.Status, r.Body, want)
		}
	}
	for _, path := range []string{"/repository/default/upstream/x", "/repository/default/all/x"} {
		if r := env.Do(t, http.MethodPut, path, strings.NewReader("x"), nil); r.Status != http.StatusMethodNotAllowed {
			t.Errorf("PUT %s = %d, want 405", path, r.Status)
		}
	}
}
