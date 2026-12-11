// SPDX-License-Identifier: EUPL-1.2

package lfs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func oid(
	content string,
) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// askBatch posts a batch to the repository at address and decodes the answer.
func askBatch(
	t *testing.T,
	env *coretest.Env,
	address string,
	operation string,
	contents ...string,
) (int, batchResponse) {
	t.Helper()
	objects := make([]string, len(contents))
	for i, c := range contents {
		objects[i] = `{"oid":"` + oid(c) + `","size":` + strconv.Itoa(len(c)) + `}`
	}
	body := `{"operation":"` + operation + `","transfers":["basic"],"objects":[` + strings.Join(objects, ",") + `]}`
	resp := env.Do(t, http.MethodPost, address+"info/lfs/objects/batch", strings.NewReader(body), http.Header{"Content-Type": {mediaType}})
	var out batchResponse
	if resp.Status == http.StatusOK {
		if err := json.Unmarshal([]byte(resp.Body), &out); err != nil {
			t.Fatalf("batch answer %s: %v", resp.Body, err)
		}
		if resp.Header.Get("Content-Type") != mediaType {
			t.Errorf("batch answered as %s, want %s", resp.Header.Get("Content-Type"), mediaType)
		}
	}
	return resp.Status, out
}

func TestOnlyTheBatchIsAReadingPost(t *testing.T) {
	for _, c := range []struct {
		method, path string
		reads        bool
	}{
		{http.MethodPost, "/info/lfs/objects/batch", true},
		{http.MethodPut, "/info/lfs/objects/batch", false},
		{http.MethodPost, "/info/lfs/locks", false},
	} {
		if got := (Format{}).Reads(httptest.NewRequest(c.method, c.path, nil)); got != c.reads {
			t.Errorf("Reads(%s %s) = %v, want %v", c.method, c.path, got, c.reads)
		}
	}
}

func TestAnObjectIsUploadedOnceAndDownloadedByItsHash(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "lfs", Format: "gitlfs", Type: meta.Hosted})
	address := "/repository/default/lfs/"
	status, up := askBatch(t, env, address, "upload", "big file")
	if status != http.StatusOK || up.Transfer != "basic" || len(up.Objects) != 1 {
		t.Fatalf("upload batch = %d %+v", status, up)
	}
	upload := up.Objects[0].Actions["upload"]
	if upload.Href != env.URL+address+"info/lfs/objects/"+oid("big file") || !strings.HasPrefix(upload.Header["Authorization"], "Basic ") {
		t.Errorf("upload action = %+v, want the object's absolute link with the batch's credentials", upload)
	}
	put := func(content string) coretest.Response {
		return env.Do(t, http.MethodPut, address+"info/lfs/objects/"+oid("big file"), strings.NewReader(content), nil)
	}
	if r := put("not the file"); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, "does not hash") {
		t.Errorf("PUT content of another hash = %d %s, want 400", r.Status, r.Body)
	}
	if r := put("big file"); r.Status != http.StatusOK {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if r := put("big file"); r.Status != http.StatusOK {
		t.Errorf("PUT the same object again = %d, want 200", r.Status)
	}
	if _, again := askBatch(t, env, address, "upload", "big file"); again.Objects[0].Actions != nil {
		t.Errorf("upload batch of a held object = %+v, want no action", again.Objects[0])
	}
	_, down := askBatch(t, env, address, "download", "big file", "missing")
	if down.Objects[0].Actions["download"].Href != upload.Href || down.Objects[1].Error == nil || down.Objects[1].Error.Code != http.StatusNotFound {
		t.Errorf("download batch = %+v, want a link to the held object and 404 for the other", down.Objects)
	}
	if r := env.Do(t, http.MethodGet, address+"info/lfs/objects/"+oid("big file"), nil, nil); r.Status != http.StatusOK || r.Body != "big file" {
		t.Errorf("GET object = %d %q", r.Status, r.Body)
	}
}

func TestADownloadIsAReadAndAnUploadAWrite(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "lfs", Format: "gitlfs", Type: meta.Hosted, AnonymousRead: true})
	env.User = ""
	if status, _ := askBatch(t, env, "/repository/default/lfs/", "download", "x"); status != http.StatusOK {
		t.Errorf("anonymous download batch = %d, want 200: asking where objects are is a read", status)
	}
	if status, _ := askBatch(t, env, "/repository/default/lfs/", "upload", "x"); status != http.StatusUnauthorized {
		t.Errorf("anonymous upload batch = %d, want 401", status)
	}
}

func TestAGroupServesDownloadsAndRefusesUploads(t *testing.T) {
	env := coretest.New(t, Format{})
	hosted := env.Repository(t, meta.Repository{Name: "lfs", Format: "gitlfs", Type: meta.Hosted})
	env.Group(t, "lfs-all", "gitlfs", hosted)
	if r := env.Do(t, http.MethodPut, "/repository/default/lfs/info/lfs/objects/"+oid("shared"), strings.NewReader("shared"), nil); r.Status != http.StatusOK {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if _, down := askBatch(t, env, "/repository/default/lfs-all/", "download", "shared"); down.Objects[0].Actions["download"].Href == "" {
		t.Errorf("download batch through the group = %+v, want a link", down.Objects[0])
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/lfs-all/info/lfs/objects/"+oid("shared"), nil, nil); r.Body != "shared" {
		t.Errorf("GET through the group = %d %q", r.Status, r.Body)
	}
	if status, _ := askBatch(t, env, "/repository/default/lfs-all/", "upload", "new"); status != http.StatusForbidden {
		t.Errorf("upload batch to a group = %d, want 403", status)
	}
}

func TestAMalformedBatchIsRefused(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "lfs", Format: "gitlfs", Type: meta.Hosted})
	batch := func(body string) coretest.Response {
		return env.Do(t, http.MethodPost, "/repository/default/lfs/info/lfs/objects/batch", strings.NewReader(body), nil)
	}
	for body, want := range map[string]int{
		"not JSON":                            http.StatusBadRequest,
		`{"operation":"verify","objects":[]}`: http.StatusUnprocessableEntity,
		`{"operation":"download","transfers":["ssh"],"objects":[]}`: http.StatusUnprocessableEntity,
	} {
		if r := batch(body); r.Status != want || !strings.Contains(r.Body, `"message"`) {
			t.Errorf("batch %s = %d %s, want %d with a message", body, r.Status, r.Body, want)
		}
	}
	if r := batch(`{"operation":"download","objects":[` + strings.Repeat(`{"oid":"`+oid("x")+`","size":1},`, maxBatch/80) + `]}`); r.Status != http.StatusRequestEntityTooLarge {
		t.Errorf("batch past %d MiB = %d, want 413", maxBatch>>20, r.Status)
	}
	r := batch(`{"operation":"download","objects":[{"oid":"../../etc","size":1},{"oid":"` + oid("x") + `","size":-1}]}`)
	var out batchResponse
	if err := json.Unmarshal([]byte(r.Body), &out); err != nil || len(out.Objects) != 2 || out.Objects[0].Error == nil || out.Objects[1].Error == nil {
		t.Errorf("batch of invalid objects = %d %s, want each object answered with an error", r.Status, r.Body)
	}
	for method, want := range map[string]int{http.MethodDelete: http.StatusMethodNotAllowed} {
		if r := env.Do(t, method, "/repository/default/lfs/info/lfs/objects/"+oid("x"), nil, nil); r.Status != want {
			t.Errorf("%s object = %d, want %d", method, r.Status, want)
		}
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/lfs/info/lfs/objects/short", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET an invalid object name = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/lfs/info/lfs/objects/"+oid("never sent"), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("GET an object never sent = %d, want 404", r.Status)
	}
}

func TestAnObjectNeverChangesAndMayBeLarge(t *testing.T) {
	f := Format{}
	if f.Mutable("objects/" + oid("x")) {
		t.Error("an object, named by its content, must never be revalidated")
	}
	if f.MaxUpload() < 1<<30 {
		t.Errorf("MaxUpload = %d, want at least 1 GiB for large files", f.MaxUpload())
	}
}
