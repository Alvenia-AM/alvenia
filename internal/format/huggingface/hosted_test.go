// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const hostedBase = "/repository/default/hf"

func newHosted(
	t *testing.T,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "hf", Format: "huggingface", Type: meta.Hosted})
	return env
}

func sum(
	content string,
) string {
	s := sha256.Sum256([]byte(content))
	return hex.EncodeToString(s[:])
}

// commitLines posts a commit of lines to the branch of project in the repository at base, and returns its answer.
func commitLines(
	t *testing.T,
	env *coretest.Env,
	base string,
	project string,
	branch string,
	lines ...map[string]any,
) coretest.Response {
	t.Helper()
	var body strings.Builder
	for _, l := range append([]map[string]any{{"key": "header", "value": map[string]string{"summary": "a commit"}}}, lines...) {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(append(b, '\n'))
	}
	return env.Do(t, http.MethodPost, base+"/api/models/"+project+"/commit/"+branch, strings.NewReader(body.String()), http.Header{"Content-Type": {"application/x-ndjson"}})
}

func inline(
	path string,
	content string,
) map[string]any {
	return map[string]any{"key": "file", "value": map[string]string{"path": path, "content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"}}
}

// commitOid reads the revision a commit answered, failing the test unless it succeeded.
func commitOid(
	t *testing.T,
	resp coretest.Response,
) string {
	t.Helper()
	var out struct {
		Oid string `json:"commitOid"`
		URL string `json:"commitUrl"`
	}
	if resp.Status != http.StatusOK || json.Unmarshal([]byte(resp.Body), &out) != nil || !isHash(out.Oid) || !strings.HasSuffix(out.URL, "/commit/"+out.Oid) {
		t.Fatalf("commit = %d %s", resp.Status, resp.Body)
	}
	return out.Oid
}

// uploadLFS sends content through the Git LFS batch of project in the repository at base, as the client does, the
// upload address signed.
func uploadLFS(
	t *testing.T,
	env *coretest.Env,
	base string,
	project string,
	content string,
) {
	t.Helper()
	body := `{"operation":"upload","transfers":["basic"],"objects":[{"oid":"` + sum(content) + `","size":` + strconv.Itoa(len(content)) + `}]}`
	resp := env.Do(t, http.MethodPost, base+"/"+project+".git/info/lfs/objects/batch", strings.NewReader(body), nil)
	var batch struct {
		Objects []struct {
			Actions struct {
				Upload struct {
					Href string `json:"href"`
				} `json:"upload"`
			} `json:"actions"`
		} `json:"objects"`
	}
	if resp.Status != http.StatusOK || json.Unmarshal([]byte(resp.Body), &batch) != nil || len(batch.Objects) != 1 || batch.Objects[0].Actions.Upload.Href == "" {
		t.Fatalf("batch = %d %s", resp.Status, resp.Body)
	}
	href, err := url.Parse(batch.Objects[0].Actions.Upload.Href)
	if err != nil {
		t.Fatal(err)
	}
	// The client sends no credentials to the upload address.
	user := env.User
	env.User = ""
	put := env.Do(t, http.MethodPut, href.RequestURI(), strings.NewReader(content), nil)
	env.User = user
	if put.Status != http.StatusOK {
		t.Fatalf("upload to the signed address = %d %s", put.Status, put.Body)
	}
}

func TestAHostedProjectIsCommittedListedAndDownloadedAsTheClientExpects(t *testing.T) {
	env := newHosted(t)
	if r := env.Do(t, http.MethodPost, hostedBase+"/api/repos/create", strings.NewReader(`{"name":"llm","organization":"acme","type":"model"}`), nil); r.Status != http.StatusOK ||
		!strings.Contains(r.Body, `"url":"`+env.URL+hostedBase+`/acme/llm"`) {
		t.Fatalf("create = %d %s", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodPost, hostedBase+"/api/repos/create", strings.NewReader(`{"name":"llm","organization":"acme"}`), nil); r.Status != http.StatusConflict {
		t.Errorf("create again = %d, want 409, which the client may accept", r.Status)
	}
	large := strings.Repeat("weights ", lfsThreshold/8+1)
	uploadLFS(t, env, hostedBase, "acme/llm", large)
	first := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("config.json", `{"a":1}`), inline("sub/dir/notes.txt", "notes"),
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": "model.bin", "algo": "sha256", "oid": sum(large), "size": len(large)}}))

	head := env.Do(t, http.MethodHead, hostedBase+"/acme/llm/resolve/main/model.bin", nil, nil)
	if head.Status != http.StatusOK || head.Header.Get("X-Repo-Commit") != first || head.Header.Get("X-Linked-Etag") != `"`+sum(large)+`"` ||
		head.Header.Get("X-Linked-Size") != strconv.Itoa(len(large)) || head.Header.Get("X-Xet-Hash") != "" {
		t.Errorf("HEAD of the large file = %d %v", head.Status, head.Header)
	}
	if got := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/"+first+"/config.json", nil, nil); got.Status != http.StatusOK || got.Body != `{"a":1}` {
		t.Errorf("GET by revision hash = %d %q", got.Status, got.Body)
	}
	if missing := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/main/nope", nil, nil); missing.Status != http.StatusNotFound || missing.Header.Get("X-Error-Code") != "EntryNotFound" {
		t.Errorf("a missing file = %d %s", missing.Status, missing.Header.Get("X-Error-Code"))
	}
	if missing := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/v9/config.json", nil, nil); missing.Status != http.StatusNotFound ||
		missing.Header.Get("X-Error-Code") != "RevisionNotFound" {
		t.Errorf("a missing revision = %d %s", missing.Status, missing.Header.Get("X-Error-Code"))
	}
	if missing := env.Do(t, http.MethodGet, hostedBase+"/acme/none/resolve/main/config.json", nil, nil); missing.Status != http.StatusNotFound ||
		missing.Header.Get("X-Error-Code") != "RepoNotFound" {
		t.Errorf("a missing project = %d %s", missing.Status, missing.Header.Get("X-Error-Code"))
	}

	info := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/revision/main", nil, nil)
	if !strings.Contains(info.Body, `"sha":"`+first+`"`) || !strings.Contains(info.Body, `"rfilename":"sub/dir/notes.txt"`) {
		t.Errorf("revision information = %s", info.Body)
	}
	var tree []entry
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/tree/main?recursive=false", nil, nil); json.Unmarshal([]byte(r.Body), &tree) != nil || len(tree) != 3 ||
		tree[0].Path != "config.json" || tree[1].Path != "model.bin" || tree[1].LFS == nil || tree[1].LFS.Oid != sum(large) || tree[2].Type != "directory" || tree[2].Path != "sub" {
		t.Errorf("tree of the root = %s", r.Body)
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/tree/main/sub?recursive=true", nil, nil); !strings.Contains(r.Body, `"path":"sub/dir"`) || !strings.Contains(r.Body, `"path":"sub/dir/notes.txt"`) {
		t.Errorf("recursive tree of sub = %s", r.Body)
	}
	paths := env.Do(t, http.MethodPost, hostedBase+"/api/models/acme/llm/paths-info/main", strings.NewReader("paths=sub&paths=config.json&paths=nope"),
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}})
	var infos []entry
	if err := json.Unmarshal([]byte(paths.Body), &infos); err != nil || len(infos) != 2 || infos[0].Type != "directory" || infos[0].Path != "sub" ||
		infos[1].Type != "file" || infos[1].Path != "config.json" {
		t.Errorf("paths-info = %s, want the folder sub then config.json, nope left out", paths.Body)
	}

	// The same files again change nothing: the head answers.
	if again := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("config.json", `{"a":1}`))); again != first {
		t.Errorf("commit changing nothing = %s, want the head %s", again, first)
	}
	second := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", map[string]any{"key": "deletedFolder", "value": map[string]string{"path": "sub"}}))
	if r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/main/sub/dir/notes.txt", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a file of a deleted folder = %d", r.Status)
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/"+first+"/sub/dir/notes.txt", nil, nil); r.Body != "notes" {
		t.Errorf("the file at the first revision = %d %q, want it kept", r.Status, r.Body)
	}
	stale := commitLines(t, env, hostedBase, "acme/llm", "main", map[string]any{"key": "header", "value": map[string]string{"parentCommit": first}}, inline("x", "y"))
	if stale.Status != http.StatusConflict {
		t.Errorf("commit on a head that moved to %s = %d %s", second, stale.Status, stale.Body)
	}
}

func TestBranchesAndTagsNameRevisionsAndATagNeverMoves(t *testing.T) {
	env := newHosted(t)
	first := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("a", "1")))
	second := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("a", "2")))
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/models/acme/llm/tag/" + first, `{"tag":"v1"}`, http.StatusOK},
		{http.MethodPost, "/api/models/acme/llm/tag/" + second, `{"tag":"v1"}`, http.StatusConflict},
		{http.MethodPost, "/api/models/acme/llm/branch/dev", `{"startingPoint":"` + first + `"}`, http.StatusOK},
		{http.MethodPost, "/api/models/acme/llm/branch/dev", `{}`, http.StatusConflict},
	} {
		if r := env.Do(t, c.method, hostedBase+c.path, strings.NewReader(c.body), nil); r.Status != c.status {
			t.Errorf("%s %s %s = %d %s, want %d", c.method, c.path, c.body, r.Status, r.Body, c.status)
		}
	}
	for ref, want := range map[string]string{"v1": "1", "dev": "1", "main": "2"} {
		if r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/"+ref+"/a", nil, nil); r.Body != want {
			t.Errorf("a at %s = %q, want %q", ref, r.Body, want)
		}
	}
	refs := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/refs", nil, nil)
	if !strings.Contains(refs.Body, `{"name":"v1","ref":"refs/tags/v1","targetCommit":"`+first+`"}`) || !strings.Contains(refs.Body, `"converts":[]`) {
		t.Errorf("refs = %s", refs.Body)
	}
	if r := env.Do(t, http.MethodDelete, hostedBase+"/api/models/acme/llm/branch/dev", nil, nil); r.Status != http.StatusOK {
		t.Errorf("delete the branch = %d", r.Status)
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/dev/a", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a at the deleted branch = %d", r.Status)
	}
}

func TestACommitNamesOnlyContentItsRepositoryReceivedOrItsCommitterReads(t *testing.T) {
	env := newHosted(t)
	env.Repository(t, meta.Repository{Name: "secret", Format: "huggingface", Type: meta.Hosted})
	secret := strings.Repeat("secret ", lfsThreshold/7+1)
	body := `{"operation":"upload","objects":[{"oid":"` + sum(secret) + `","size":` + strconv.Itoa(len(secret)) + `}]}`
	// The administrator uploads it to the secret repository.
	uploadLFS(t, env, "/repository/default/secret", "acme/s", secret)
	commitOid(t, commitLines(t, env, "/repository/default/secret", "acme/s", "main",
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": "w", "algo": "sha256", "oid": sum(secret), "size": len(secret)}}))

	// A user writing to hf only knows its SHA-256.
	if _, err := env.Auth.CreateUser(t.Context(), "dev", "dev-password", false); err != nil {
		t.Fatal(err)
	}
	if err := env.DB.SetMembership(t.Context(), mustUserID(t, env, "dev"), env.Org.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	hf, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "hf")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Auth.Grant(t.Context(), mustUserID(t, env, "dev"), hf.ID, "write"); err != nil {
		t.Fatal(err)
	}
	env.User, env.Password = "dev", "dev-password"
	batch := env.Do(t, http.MethodPost, hostedBase+"/dev/mine.git/info/lfs/objects/batch", strings.NewReader(body), nil)
	if !strings.Contains(batch.Body, `"upload"`) {
		t.Errorf("a batch for content of an unreadable repository answers it held: %s", batch.Body)
	}
	steal := commitLines(t, env, hostedBase, "dev/mine", "main",
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": "w", "algo": "sha256", "oid": sum(secret), "size": len(secret)}})
	// It learns no more than of content never stored: the answers are alike.
	unknown := "never stored"
	never := commitLines(t, env, hostedBase, "dev/mine", "main",
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": "w", "algo": "sha256", "oid": sum(unknown), "size": len(unknown)}})
	if steal.Status != http.StatusBadRequest || steal.Body != never.Body || steal.Header.Get("X-Error-Message") != never.Header.Get("X-Error-Message") {
		t.Errorf("commit naming content of an unreadable repository = %d %s, want 400 as for content never stored: %d %s", steal.Status, steal.Body, never.Status, never.Body)
	}
}

func TestALostFileAnswersAnErrorWithoutTheHeadersOfTheFile(t *testing.T) {
	env := newHosted(t)
	commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("a.txt", "content")))
	lost := sum("content")
	root, err := os.OpenRoot(env.BlobRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = root.Close()
	})
	removed := 0
	if err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != lost {
			return err
		}
		removed++
		return root.Remove(p)
	}); err != nil || removed != 1 {
		t.Fatalf("removed %d blobs of the content, %v; want its one", removed, err)
	}
	r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/main/a.txt", nil, nil)
	// Lost, not missing: a record names it, so the server failed.
	if r.Status != http.StatusInternalServerError || r.Header.Get("X-Linked-Size") != "" || r.Header.Get("ETag") != "" {
		t.Errorf("a file whose content is lost = %d %v, want 500 without the file's headers", r.Status, r.Header)
	}
}

func mustUserID(
	t *testing.T,
	env *coretest.Env,
	name string,
) int64 {
	t.Helper()
	u, err := env.Auth.UserByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u.UserID
}

func TestAProxyOrAGroupTakesNoCommit(t *testing.T) {
	env := newHosted(t)
	hub := env.Repository(t, meta.Repository{Name: "hub", Format: "huggingface", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:9/"})
	env.Group(t, "all", "huggingface", hub)
	for _, base := range []string{"/repository/default/hub", "/repository/default/all"} {
		if r := commitLines(t, env, base, "acme/llm", "main", inline("a", "1")); r.Status != http.StatusMethodNotAllowed {
			t.Errorf("commit to %s = %d, want 405", base, r.Status)
		}
		if r := env.Do(t, http.MethodGet, base+"/api/models/acme/llm/xet-write-token/main", nil, nil); r.Status != http.StatusMethodNotAllowed {
			t.Errorf("a Xet write token of %s = %d, want 405", base, r.Status)
		}
	}
}
