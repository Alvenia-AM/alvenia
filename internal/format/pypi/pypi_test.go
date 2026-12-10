// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestNormalize(t *testing.T) {
	for name, want := range map[string]string{"Acme_Tool": "acme-tool", "zope.interface": "zope-interface", "a--_.b": "a-b", "six": "six"} {
		if got := normalize(name); got != want {
			t.Errorf("normalize(%s) = %s, want %s", name, got, want)
		}
	}
}

func TestOnlyProjectPagesAreMutable(t *testing.T) {
	if !(Format{}).Mutable("simple/six") || (Format{}).Mutable("packages/six/1.16.0/six-1.16.0.tar.gz") {
		t.Error("a project page must be revalidated and a file never")
	}
}

func TestLocalLinks(t *testing.T) {
	page := `<a href="https://files.pythonhosted.org/packages/ab/cd/six-1.16.0.tar.gz#sha256=abc" data-requires-python="&gt;=3.8">six</a>` +
		`<a href="../../packages/six/1.0/six-1.0.tar.gz#sha256=def">local</a>`
	want := `<a href="../../packages/files.pythonhosted.org/packages/ab/cd/six-1.16.0.tar.gz#sha256=abc" data-requires-python="&gt;=3.8">six</a>` +
		`<a href="../../packages/six/1.0/six-1.0.tar.gz#sha256=def">local</a>`
	if got := string(localLinks([]byte(page))); got != want {
		t.Errorf("localLinks =\n%s\nwant\n%s", got, want)
	}
}

// form builds the multipart body twine sends for one file.
func form(
	t *testing.T,
	fields map[string]string,
	filename string,
	content string,
) (*bytes.Buffer, http.Header) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("content", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte(content))
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &b, http.Header{"Content-Type": {mw.FormDataContentType()}}
}

func sha(
	s string,
) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestAnUploadPastTheLimitIsAnswered413AndABrokenOne400(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted, MaxUploadBytes: 2048})
	fields := map[string]string{":action": "file_upload", "name": "acme", "version": "1.0.0"}
	body, header := form(t, fields, "acme-1.0.0.tar.gz", strings.Repeat("x", 4096))
	if r := env.Do(t, http.MethodPost, "/repository/default/py/", body, header); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("a form of 4 KiB = %d %s, want 413", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPost, "/repository/default/py/", strings.NewReader("not a form"), header); r.Status != http.StatusBadRequest {
		t.Errorf("a broken form = %d, want 400", r.Status)
	}
}

func TestAFormCutShortWhileTheFileStreamsIsTheClients(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	body, header := form(t, map[string]string{":action": "file_upload", "name": "acme", "version": "1.0.0"}, "acme-1.0.0.tar.gz", "sdist content")
	cut := body.Bytes()[:body.Len()-30]
	if r := env.Do(t, http.MethodPost, "/repository/default/py/", bytes.NewReader(cut), header); r.Status != http.StatusBadRequest {
		t.Errorf("a form cut in its file = %d %s, want 400", r.Status, r.Body)
	}
}

func TestAFileSentBeforeTheFieldsThatNameItIsRefused(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, err := mw.CreateFormFile("content", "acme-1.0.0.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("sdist"))
	for k, v := range map[string]string{":action": "file_upload", "name": "acme", "version": "1.0.0"} {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	r := env.Do(t, http.MethodPost, "/repository/default/py/", &b, http.Header{"Content-Type": {mw.FormDataContentType()}})
	if r.Status != http.StatusBadRequest {
		t.Errorf("the file before its fields = %d %s, want 400", r.Status, r.Body)
	}
	if page := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme/", nil, nil); page.Status == http.StatusOK && strings.Contains(page.Body, "acme-1.0.0") {
		t.Error("the refused file is listed")
	}
}

func TestUploadingToAHostedRepository(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	upload := func(fields map[string]string, filename string, content string) coretest.Response {
		body, header := form(t, fields, filename, content)
		return env.Do(t, http.MethodPost, "/repository/default/py/", body, header)
	}
	fields := map[string]string{":action": "file_upload", "name": "Acme_Tool", "version": "1.0.0", "sha256_digest": sha("wheel")}
	if r := upload(fields, "acme_tool-1.0.0-py3-none-any.whl", "wheel"); r.Status != http.StatusOK {
		t.Fatalf("upload = %d %s", r.Status, r.Body)
	}
	if r := upload(fields, "acme_tool-1.0.0-py3-none-any.whl", "wheel"); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "already exists") {
		t.Errorf("uploading the same file again = %d %s", r.Status, r.Body)
	}
	if r := upload(map[string]string{":action": "file_upload", "name": "acme-tool", "version": "1.0.1", "sha256_digest": sha("other")}, "acme_tool-1.0.1.tar.gz", "sdist"); r.Status != http.StatusBadRequest {
		t.Errorf("content not matching its digest = %d, want 400", r.Status)
	}
	if r := upload(map[string]string{":action": "file_upload", "name": "acme-tool", "version": "1.0.1"}, "acme_tool-1.0.1.exe", "x"); r.Status != http.StatusBadRequest {
		t.Errorf("a non-distribution file = %d, want 400", r.Status)
	}

	page := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme-tool/", nil, nil)
	link := `href="../../packages/acme-tool/1.0.0/acme_tool-1.0.0-py3-none-any.whl#sha256=` + sha("wheel") + `"`
	if page.Status != http.StatusOK || !strings.Contains(page.Body, link) || strings.Contains(page.Body, "1.0.1") {
		t.Errorf("project page = %d %s", page.Status, page.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/py/packages/acme-tool/1.0.0/acme_tool-1.0.0-py3-none-any.whl", nil, nil); r.Body != "wheel" {
		t.Errorf("file = %q", r.Body)
	}
	for from, to := range map[string]string{
		"/repository/default/py/simple/Acme_Tool/": "/repository/default/py/simple/acme-tool/",
		"/repository/default/py/simple/acme-tool":  "/repository/default/py/simple/acme-tool/",
	} {
		if r := env.Do(t, http.MethodGet, from, nil, nil); r.Status != http.StatusMovedPermanently || r.Header.Get("Location") != to {
			t.Errorf("GET %s = %d to %s, want a redirect to %s", from, r.Status, r.Header.Get("Location"), to)
		}
	}
}

func TestAProxyServesTheRemoteFilesThroughItself(t *testing.T) {
	var foreign int
	var remote *httptest.Server
	remote = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/simple/six/":
			_, _ = w.Write([]byte(`<a href="` + remote.URL + `/files/six-1.16.0.tar.gz#sha256=` + sha("six") + `">six-1.16.0.tar.gz</a>` +
				`<a href="https://evil.example/x.tar.gz">x</a>`))
		case "/files/six-1.16.0.tar.gz":
			_, _ = w.Write([]byte("six"))
		default:
			foreign++
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "upstream", Format: "pypi", Type: meta.Proxy, RemoteURL: remote.URL + "/simple/"})

	page := env.Do(t, http.MethodGet, "/repository/default/upstream/simple/six/", nil, nil).Body
	host := strings.TrimPrefix(remote.URL, "http://")
	if !strings.Contains(page, `href="../../packages/`+host+`/files/six-1.16.0.tar.gz#sha256=`+sha("six")+`"`) {
		t.Errorf("page links were not made local: %s", page)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/upstream/packages/"+host+"/files/six-1.16.0.tar.gz", nil, nil); r.Status != http.StatusOK || r.Body != "six" {
		t.Errorf("file through the proxy = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/upstream/packages/evil.example/x.tar.gz", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a file on a foreign host = %d, want 404 without fetching it", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/upstream/simple/missing/", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", r.Status)
	}
	if foreign != 1 {
		t.Errorf("remote got %d unexpected requests, want only the unknown project", foreign)
	}
}
