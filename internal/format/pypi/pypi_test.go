// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestARemotePageKeepsWhatItSaysOfEachFileItsLinksMadeLocal(t *testing.T) {
	page := `<!DOCTYPE html><html><body>` +
		`<a href="https://files.pythonhosted.org/packages/ab/six-1.16.0-py3-none-any.whl#sha256=abc" data-requires-python="&gt;=3.8"` +
		` data-dist-info-metadata="sha256=def">six-1.16.0-py3-none-any.whl</a><br>` +
		`<a href="../../packages/six/1.0/six-1.0.tar.gz#sha256=123" data-yanked="broken">six-1.0.tar.gz</a></body></html>`
	files, err := parsePage(strings.NewReader(page))
	if err != nil || len(files) != 2 {
		t.Fatalf("parsePage = %+v, %v", files, err)
	}
	for i := range files {
		files[i].URL = localURL(files[i].URL)
	}
	got := string(projectHTML("six", files))
	for _, want := range []string{
		`<a href="../../packages/files.pythonhosted.org/packages/ab/six-1.16.0-py3-none-any.whl#sha256=abc" data-requires-python="&gt;=3.8"` +
			` data-dist-info-metadata="sha256=def" data-core-metadata="sha256=def">six-1.16.0-py3-none-any.whl</a>`,
		`<a href="../../packages/six/1.0/six-1.0.tar.gz#sha256=123" data-yanked="broken">six-1.0.tar.gz</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("page served =\n%s\nwant it to hold\n%s", got, want)
		}
	}
	body, err := projectJSON("six", files)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Files []struct {
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython string            `json:"requires-python"`
			CoreMetadata   map[string]string `json:"core-metadata"`
			Yanked         any               `json:"yanked"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Files) != 2 {
		t.Fatalf("projectJSON = %s, %v", body, err)
	}
	if f := doc.Files[0]; f.Hashes["sha256"] != "abc" || f.RequiresPython != ">=3.8" || f.CoreMetadata["sha256"] != "def" || f.Yanked != nil {
		t.Errorf("first file in JSON = %+v", f)
	}
	if f := doc.Files[1]; f.Yanked != "broken" || f.CoreMetadata != nil {
		t.Errorf("yanked file in JSON = %+v", f)
	}
}

func TestTheFormatIsNegotiatedAsPEP691Says(t *testing.T) {
	for _, c := range []struct{ accept, want string }{
		{"", "text/html"},
		{"application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.01", jsonType},
		{"application/vnd.pypi.simple.v1+json;q=0.1, text/html", "text/html"},
		{"application/vnd.pypi.simple.latest+json", jsonType},
		{"application/vnd.pypi.simple.v1+html", htmlType},
		{"application/xml", "text/html"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/simple/six/", nil)
		r.Header.Set("Accept", c.accept)
		if got := format(r); got != c.want {
			t.Errorf("Accept %q = %s, want %s", c.accept, got, c.want)
		}
	}
	if got := format(httptest.NewRequest(http.MethodGet, "/simple/six/?format="+url.QueryEscape(jsonType), nil)); got != jsonType {
		t.Errorf("?format= = %s, want JSON", got)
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

// wheel builds a wheel holding metadata as its core metadata.
func wheel(
	t *testing.T,
	metadata string,
) string {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, content := range map[string]string{"acme_tool/__init__.py": "", "acme_tool-1.0.0.dist-info/METADATA": metadata} {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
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
	whl := wheel(t, "Metadata-Version: 2.1\nName: Acme_Tool\nVersion: 1.0.0\n")
	fields := map[string]string{":action": "file_upload", "name": "Acme_Tool", "version": "1.0.0", "sha256_digest": sha(whl)}
	if r := upload(fields, "acme_tool-1.0.0-py3-none-any.whl", whl); r.Status != http.StatusOK {
		t.Fatalf("upload = %d %s", r.Status, r.Body)
	}
	if r := upload(fields, "acme_tool-1.0.0-py3-none-any.whl", whl); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "already exists") {
		t.Errorf("uploading the same file again = %d %s", r.Status, r.Body)
	}
	if r := upload(map[string]string{":action": "file_upload", "name": "acme-tool", "version": "1.0.1", "sha256_digest": sha("other")}, "acme_tool-1.0.1.tar.gz", "sdist"); r.Status != http.StatusBadRequest {
		t.Errorf("content not matching its digest = %d, want 400", r.Status)
	}
	if r := upload(map[string]string{":action": "file_upload", "name": "acme-tool", "version": "1.0.1"}, "acme_tool-1.0.1.exe", "x"); r.Status != http.StatusBadRequest {
		t.Errorf("a non-distribution file = %d, want 400", r.Status)
	}

	page := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme-tool/", nil, nil)
	link := `href="../../packages/acme-tool/1.0.0/acme_tool-1.0.0-py3-none-any.whl#sha256=` + sha(whl) + `"`
	if page.Status != http.StatusOK || !strings.Contains(page.Body, link) || strings.Contains(page.Body, "1.0.1") {
		t.Errorf("project page = %d %s", page.Status, page.Body)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/py/packages/acme-tool/1.0.0/acme_tool-1.0.0-py3-none-any.whl", nil, nil); r.Body != whl {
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

func TestAWheelServesItsCoreMetadataAndThePagesSpeakJSONWhenAsked(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	metadata := "Metadata-Version: 2.1\nName: acme-tool\nVersion: 1.0.0\nRequires-Python: >=3.9\n"
	whl := wheel(t, metadata)
	body, header := form(t, map[string]string{":action": "file_upload", "name": "acme-tool", "version": "1.0.0", "requires_python": ">=3.9"},
		"acme_tool-1.0.0-py3-none-any.whl", whl)
	if r := env.Do(t, http.MethodPost, "/repository/default/py/", body, header); r.Status != http.StatusOK {
		t.Fatalf("upload = %d %s", r.Status, r.Body)
	}
	if r := twine(t, env, "acme-tool", "1.0.1", "acme_tool-1.0.1-py3-none-any.whl", "not a zip"); r.Status != http.StatusBadRequest {
		t.Errorf("a wheel that is no zip = %d, want 400", r.Status)
	}
	file := "/repository/default/py/packages/acme-tool/1.0.0/acme_tool-1.0.0-py3-none-any.whl"
	if r := env.Do(t, http.MethodGet, file+".metadata", nil, nil); r.Status != http.StatusOK || r.Body != metadata {
		t.Errorf("core metadata = %d %q", r.Status, r.Body)
	}
	page := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme-tool/", nil, nil)
	if !strings.Contains(page.Body, `data-requires-python="&gt;=3.9"`) || !strings.Contains(page.Body, `data-core-metadata="sha256=`+sha(metadata)+`"`) {
		t.Errorf("HTML page = %s", page.Body)
	}
	asJSON := http.Header{"Accept": {jsonType + ", text/html;q=0.1"}}
	page = env.Do(t, http.MethodGet, "/repository/default/py/simple/acme-tool/", nil, asJSON)
	var doc struct {
		Name  string `json:"name"`
		Files []struct {
			Filename     string            `json:"filename"`
			CoreMetadata map[string]string `json:"core-metadata"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(page.Body), &doc); err != nil || page.Header.Get("Content-Type") != jsonType || doc.Name != "acme-tool" ||
		len(doc.Files) != 1 || doc.Files[0].CoreMetadata["sha256"] != sha(metadata) {
		t.Errorf("JSON page = %s %s, %v", page.Header.Get("Content-Type"), page.Body, err)
	}
	root := env.Do(t, http.MethodGet, "/repository/default/py/simple/", nil, asJSON)
	if !strings.Contains(root.Body, `"projects":[{"name":"acme-tool"}]`) {
		t.Errorf("JSON root = %s", root.Body)
	}
}

// twine sends one file as twine does.
func twine(
	t *testing.T,
	env *coretest.Env,
	name string,
	version string,
	filename string,
	content string,
) coretest.Response {
	t.Helper()
	body, header := form(t, map[string]string{":action": "file_upload", "name": name, "version": version}, filename, content)
	return env.Do(t, http.MethodPost, "/repository/default/py/", body, header)
}

func TestDeletingAFileRewritesItsProjectAndTheLastOneTakesTheProjectAway(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	for _, v := range []string{"1.0", "1.1"} {
		if r := twine(t, env, "acme", v, "acme-"+v+".tar.gz", "sdist "+v); r.Status != http.StatusOK {
			t.Fatalf("upload %s = %d %s", v, r.Status, r.Body)
		}
	}
	files := "/repository/default/py/packages/acme/"
	if r := env.Do(t, http.MethodDelete, files+"1.0/acme-1.0.tar.gz", nil, nil); r.Status != http.StatusNoContent {
		t.Fatalf("DELETE 1.0 = %d %s", r.Status, r.Body)
	}
	if page := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme/", nil, nil).Body; strings.Contains(page, "acme-1.0.tar.gz") || !strings.Contains(page, "acme-1.1.tar.gz") {
		t.Errorf("page after deleting 1.0 = %s", page)
	}
	if r := env.Do(t, http.MethodGet, files+"1.0/acme-1.0.tar.gz", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a deleted file = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodDelete, files+"1.1/acme-1.1.tar.gz", nil, nil); r.Status != http.StatusNoContent {
		t.Fatalf("DELETE 1.1 = %d", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/py/simple/acme/", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a project with no file left = %d, want 404", r.Status)
	}
	if root := env.Do(t, http.MethodGet, "/repository/default/py/simple/", nil, nil).Body; strings.Contains(root, "acme") {
		t.Errorf("root still lists the project: %s", root)
	}
	if r := env.Do(t, http.MethodDelete, files+"1.1/acme-1.1.tar.gz", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("deleting again = %d, want 404", r.Status)
	}
}

func TestTheRootListsTheProjectsOfEveryRepositoryAGroupStandsFor(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/simple/" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`<html><body><a href="/simple/six/">six</a><a href="/simple/django-stuff/">Django_Stuff</a></body></html>`))
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "upstream", Format: "pypi", Type: meta.Proxy, RemoteURL: remote.URL + "/simple/"})
	env.Group(t, "py-all", "pypi", hosted, proxy)
	if r := twine(t, env, "acme", "1.0", "acme-1.0.tar.gz", "sdist"); r.Status != http.StatusOK {
		t.Fatalf("upload = %d", r.Status)
	}
	root := env.Do(t, http.MethodGet, "/repository/default/py-all/simple/", nil, nil).Body
	for _, want := range []string{`<a href="acme/">acme</a>`, `<a href="django-stuff/">django-stuff</a>`, `<a href="six/">six</a>`} {
		if !strings.Contains(root, want) {
			t.Errorf("group root = %s, want %s", root, want)
		}
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/py-all/simple", nil, nil); r.Status != http.StatusMovedPermanently {
		t.Errorf("/simple without slash = %d, want a redirect", r.Status)
	}
	if r := env.Do(t, http.MethodDelete, "/repository/default/upstream/packages/six/1.0/six-1.0.tar.gz", nil, nil); r.Status == http.StatusNoContent {
		t.Error("a proxy deleted a file")
	}
}

func TestAGroupPageListsTheFilesOfEveryRepositoryTheFirstWinningAFileName(t *testing.T) {
	var remote *httptest.Server
	remote = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/simple/acme/":
			_, _ = w.Write([]byte(`<a href="` + remote.URL + `/files/acme-0.9.tar.gz#sha256=` + sha("old") + `">acme-0.9.tar.gz</a>` +
				`<a href="` + remote.URL + `/files/acme-1.0.tar.gz#sha256=` + sha("theirs") + `">acme-1.0.tar.gz</a>`))
		case "/files/acme-0.9.tar.gz":
			_, _ = w.Write([]byte("old"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "py", Format: "pypi", Type: meta.Hosted})
	proxy := env.Repository(t, meta.Repository{Name: "upstream", Format: "pypi", Type: meta.Proxy, RemoteURL: remote.URL + "/simple/"})
	env.Group(t, "py-all", "pypi", hosted, proxy)
	if r := twine(t, env, "acme", "1.0", "acme-1.0.tar.gz", "ours"); r.Status != http.StatusOK {
		t.Fatalf("upload = %d", r.Status)
	}
	group := "/repository/default/py-all/"
	page := env.Do(t, http.MethodGet, group+"simple/acme/", nil, nil).Body
	host := strings.TrimPrefix(remote.URL, "http://")
	for _, want := range []string{`href="../../packages/acme/1.0/acme-1.0.tar.gz#sha256=` + sha("ours") + `"`, `href="../../packages/` + host + `/files/acme-0.9.tar.gz#sha256=` + sha("old") + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("group page = %s, want %s", page, want)
		}
	}
	if n := strings.Count(page, ">acme-1.0.tar.gz<"); n != 1 {
		t.Errorf("acme-1.0.tar.gz listed %d times, want once, from the first member", n)
	}
	for file, want := range map[string]string{"packages/acme/1.0/acme-1.0.tar.gz": "ours", "packages/" + host + "/files/acme-0.9.tar.gz": "old"} {
		if r := env.Do(t, http.MethodGet, group+file, nil, nil); r.Status != http.StatusOK || r.Body != want {
			t.Errorf("%s through the group = %d %q, want %q", file, r.Status, r.Body, want)
		}
	}
	asJSON := http.Header{"Accept": {jsonType}}
	if body := env.Do(t, http.MethodGet, group+"simple/acme/", nil, asJSON).Body; strings.Count(body, `"filename"`) != 2 {
		t.Errorf("JSON group page = %s, want two files", body)
	}
	if r := env.Do(t, http.MethodGet, group+"simple/missing/", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a project no member knows = %d, want 404", r.Status)
	}
}
