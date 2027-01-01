// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
)

func TestPreuploadSendsLargeFilesAsideAndNamesThoseTheBranchHolds(t *testing.T) {
	env := newHosted(t)
	large := strings.Repeat("l", lfsThreshold)
	uploadLFS(t, env, hostedBase, "acme/llm", large)
	head := commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main",
		map[string]any{"key": "lfsFile", "value": map[string]any{"path": "w.bin", "algo": "sha256", "oid": sum(large), "size": len(large)}}))
	body := `{"files":[{"path":"w.bin","size":` + strconv.Itoa(lfsThreshold) + `},{"path":"new.bin","size":` + strconv.Itoa(lfsThreshold) + `},{"path":"a.txt","size":3}]}`
	r := env.Do(t, http.MethodPost, hostedBase+"/api/models/acme/llm/preupload/main", strings.NewReader(body), nil)
	var out struct {
		Files []struct {
			Path, UploadMode, Oid string
			ShouldIgnore          bool
		} `json:"files"`
		CommitOid string `json:"commitOid"`
	}
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil || len(out.Files) != 3 || out.CommitOid != head {
		t.Fatalf("preupload = %d %s", r.Status, r.Body)
	}
	for i, want := range []struct{ mode, oid string }{{"lfs", sum(large)}, {"lfs", ""}, {"regular", ""}} {
		if f := out.Files[i]; f.UploadMode != want.mode || f.Oid != want.oid || f.ShouldIgnore {
			t.Errorf("file %s = %+v, want %s named %q", f.Path, f, want.mode, want.oid)
		}
	}
	// A project without revision yet: every file goes, none is named.
	if r := env.Do(t, http.MethodPost, hostedBase+"/api/models/acme/new/preupload/main", strings.NewReader(body), nil); r.Status != http.StatusOK || strings.Contains(r.Body, sum(large)) {
		t.Errorf("preupload to a new project = %d %s", r.Status, r.Body)
	}
	many := `{"files":[` + strings.Repeat(`{"path":"x","size":1},`, maxPreupload) + `{"path":"x","size":1}]}`
	if r := env.Do(t, http.MethodPost, hostedBase+"/api/models/acme/llm/preupload/main", strings.NewReader(many), nil); r.Status != http.StatusBadRequest {
		t.Errorf("preupload of more than %d files = %d, want 400", maxPreupload, r.Status)
	}
}

func TestACommitAFileOrABatchTheProtocolDoesNotKnowIsRefused(t *testing.T) {
	env := newHosted(t)
	commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("a", "1")))
	for name, line := range map[string]map[string]any{
		"an unknown operation":      {"key": "copyFile", "value": map[string]string{"path": "b"}},
		"content not in base64":     {"key": "file", "value": map[string]string{"path": "b", "content": "###", "encoding": "base64"}},
		"another encoding":          {"key": "file", "value": map[string]string{"path": "b", "content": "1", "encoding": "utf-8"}},
		"a path out of the tree":    inline("../b", "1"),
		"a large file sent inline":  inline("b", strings.Repeat("l", lfsThreshold)),
		"a file by an unknown algo": {"key": "lfsFile", "value": map[string]any{"path": "b", "algo": "md5", "oid": "00"}},
		"a file by a bad SHA-256":   {"key": "lfsFile", "value": map[string]any{"path": "b", "algo": "sha256", "oid": "nope"}},
		"a file by a bad Xet hash":  {"key": "lfsFile", "value": map[string]any{"path": "b", "algo": "xet", "oid": "nope"}},
		"a Xet file never uploaded": {"key": "lfsFile", "value": map[string]any{"path": "b", "algo": "xet", "oid": strings.Repeat("0", 64)}},
	} {
		if r := commitLines(t, env, hostedBase, "acme/llm", "main", line); r.Status != http.StatusBadRequest {
			t.Errorf("a commit of %s = %d %s, want 400", name, r.Status, r.Body)
		}
	}
	if r := env.Do(t, http.MethodPost, hostedBase+"/api/models/acme/llm/commit/main", strings.NewReader("{not json\n"), nil); r.Status != http.StatusBadRequest {
		t.Errorf("a commit that is not NDJSON = %d, want 400", r.Status)
	}
	for _, path := range []string{"/api/models/acme/llm/commit/" + hubSHA, "/api/models/acme/llm/commit/main?create_pr=1"} {
		if r := env.Do(t, http.MethodPost, hostedBase+path, strings.NewReader(`{"key":"header","value":{}}`), nil); r.Status != http.StatusBadRequest {
			t.Errorf("a commit to %s = %d, want 400: it goes to a branch, without pull requests", path, r.Status)
		}
	}
	if r := commitLines(t, env, hostedBase, "acme/llm", "dev", inline("b", "1")); r.Status != http.StatusNotFound {
		t.Errorf("a commit to a branch never made = %d, want 404", r.Status)
	}
	commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", map[string]any{"key": "deletedFile", "value": map[string]string{"path": "a"}}))
	if r := env.Do(t, http.MethodGet, hostedBase+"/acme/llm/resolve/main/a", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a file deleted by the last commit = %d, want 404", r.Status)
	}

	batch := func(body string) coretest.Response {
		return env.Do(t, http.MethodPost, hostedBase+"/acme/llm.git/info/lfs/objects/batch", strings.NewReader(body), nil)
	}
	if r := batch(`{"operation":"download","objects":[]}`); r.Status != http.StatusBadRequest {
		t.Errorf("a download batch = %d, want 400: files download through resolve", r.Status)
	}
	if r := batch(`not json`); r.Status != http.StatusBadRequest {
		t.Errorf("a batch that is not JSON = %d, want 400", r.Status)
	}
	many := `{"operation":"upload","objects":[` + strings.Repeat(`{"oid":"nope","size":1},`, maxPreupload) + `{"oid":"nope","size":1}]}`
	if r := batch(many); r.Status != http.StatusBadRequest {
		t.Errorf("a batch of more than %d objects = %d, want 400", maxPreupload, r.Status)
	}
	var answer struct {
		Objects []struct {
			Error struct {
				Code int `json:"code"`
			} `json:"error"`
			Actions struct {
				Upload struct {
					ExpiresAt time.Time `json:"expires_at"`
				} `json:"upload"`
			} `json:"actions"`
		} `json:"objects"`
	}
	r := batch(`{"operation":"upload","objects":[{"oid":"nope","size":1},{"oid":"` + sum("new") + `","size":3}]}`)
	if err := json.Unmarshal([]byte(r.Body), &answer); err != nil || len(answer.Objects) != 2 {
		t.Fatalf("a batch of two objects = %s, %v", r.Body, err)
	}
	if answer.Objects[0].Error.Code != http.StatusUnprocessableEntity {
		t.Errorf("a batch of an object that is no SHA-256 = %s, want its error", r.Body)
	}
	if !answer.Objects[1].Actions.Upload.ExpiresAt.After(time.Now()) {
		t.Errorf("the upload address of an object = %s, want an expires_at in the future", r.Body)
	}
	if r := env.Do(t, http.MethodPut, hostedBase+"/lfs/objects/"+sum("a"), strings.NewReader("b"), nil); r.Status != http.StatusBadRequest {
		t.Errorf("an object not hashing to its name = %d, want 400", r.Status)
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/lfs/objects/"+sum("a"), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a GET of an object = %d, want 404: files download through resolve", r.Status)
	}
}

func TestTheClientLearnsWhoItIsAndCreatesInItsNamespace(t *testing.T) {
	env := newHosted(t)
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/whoami-v2", nil, nil); r.Status != http.StatusOK || !strings.Contains(r.Body, `"name":"admin"`) {
		t.Errorf("whoami = %d %s", r.Status, r.Body)
	}
	r := env.Do(t, http.MethodPost, hostedBase+"/api/repos/create", strings.NewReader(`{"name":"set","type":"dataset"}`), nil)
	if r.Status != http.StatusOK || !strings.Contains(r.Body, `"url":"`+env.URL+hostedBase+`/datasets/admin/set"`) {
		t.Errorf("a dataset created without organization = %d %s, want it in the caller's namespace", r.Status, r.Body)
	}
	if info := env.Do(t, http.MethodGet, hostedBase+"/api/datasets/admin/set/revision/main", nil, nil); info.Status != http.StatusOK || strings.Contains(info.Body, "modelId") {
		t.Errorf("a dataset's information = %d %s", info.Status, info.Body)
	}
	for _, body := range []string{`{"name":"bad name","organization":"acme"}`, `{"name":"x","organization":"acme","type":"bucket"}`, `not json`} {
		if r := env.Do(t, http.MethodPost, hostedBase+"/api/repos/create", strings.NewReader(body), nil); r.Status != http.StatusBadRequest {
			t.Errorf("create %s = %d, want 400", body, r.Status)
		}
	}
	env.User = ""
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/whoami-v2", nil, nil); r.Status != http.StatusUnauthorized {
		t.Errorf("whoami of an anonymous caller = %d, want 401", r.Status)
	}
}

func TestARefIsNamedWithoutASlashAndChangedByPostOrDelete(t *testing.T) {
	env := newHosted(t)
	commitOid(t, commitLines(t, env, hostedBase, "acme/llm", "main", inline("a", "1")))
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/models/acme/llm/tag/main", `{"tag":"bad name"}`, http.StatusBadRequest},
		{http.MethodPost, "/api/models/acme/llm/tag/nowhere", `{"tag":"v1"}`, http.StatusNotFound},
		{http.MethodPost, "/api/models/acme/llm/branch/dev", `not json`, http.StatusBadRequest},
		{http.MethodPut, "/api/models/acme/llm/branch/dev", `{}`, http.StatusMethodNotAllowed},
		{http.MethodDelete, "/api/models/acme/llm/tag/v9", ``, http.StatusNotFound},
		{http.MethodPost, "/api/models/acme/llm/branch/dev/more", `{}`, http.StatusBadRequest},
	} {
		if r := env.Do(t, c.method, hostedBase+c.path, strings.NewReader(c.body), nil); r.Status != c.status {
			t.Errorf("%s %s %s = %d, want %d", c.method, c.path, c.body, r.Status, c.status)
		}
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/none/refs", nil, nil); r.Status != http.StatusNotFound || r.Header.Get("X-Error-Code") != "RepoNotFound" {
		t.Errorf("refs of a project no repository holds = %d %s", r.Status, r.Header.Get("X-Error-Code"))
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/tree/main/nowhere", nil, nil); r.Status != http.StatusNotFound || r.Header.Get("X-Error-Code") != "EntryNotFound" {
		t.Errorf("tree of a folder the revision lacks = %d %s", r.Status, r.Header.Get("X-Error-Code"))
	}
	if r := env.Do(t, http.MethodGet, hostedBase+"/api/models/acme/llm/tree/main?cursor=99", nil, nil); r.Status != http.StatusOK || r.Body != "[]\n" {
		t.Errorf("a page past the tree = %d %q, want an empty one", r.Status, r.Body)
	}
}
