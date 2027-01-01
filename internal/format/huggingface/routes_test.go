// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestAnAPICallNamesItsProjectRevisionAndFolder(t *testing.T) {
	for p, want := range map[string]apiRoute{
		"api/models/acme/llm":                      {project: project{"models", "acme/llm"}, action: "revision", rev: "main"},
		"api/models/gpt2":                          {project: project{"models", "gpt2"}, action: "revision", rev: "main"},
		"api/datasets/acme/set/tree/main/sub/dir":  {project: project{"datasets", "acme/set"}, action: "tree", rev: "main", rest: "sub/dir"},
		"api/models/gpt2/refs":                     {project: project{"models", "gpt2"}, action: "refs"},
		"api/spaces/acme/app/xet-write-token/v1.0": {project: project{"spaces", "acme/app"}, action: "xet-write-token", rev: "v1.0"},
		"api/models/acme/llm/revision/" + hubSHA:   {project: project{"models", "acme/llm"}, action: "revision", rev: hubSHA},
		// The client escapes the slashes of a revision: it stays one.
		"api/datasets/acme/set/revision/refs%2Fconvert%2Fparquet": {project: project{"datasets", "acme/set"}, action: "revision", rev: "refs/convert/parquet"},
		"api/models/acme/llm/tree/main/a%20b":                     {project: project{"models", "acme/llm"}, action: "tree", rev: "main", rest: "a b"},
	} {
		t.Run(p, func(t *testing.T) {
			if got, ok := parseAPI(p); !ok || got != want {
				t.Errorf("parseAPI(%q) = %+v, %v; want %+v", p, got, ok, want)
			}
		})
	}
	for _, p := range []string{"api/whoami-v2", "api/buckets/acme/b", "api/models/acme/llm/discussions", "api/models/../x/tree/main", "models/acme/llm",
		"api/models/xet/foo/commit/main", "api/models/acme/llm/revision/refs%2F..%2Fx", "api/models/acme/llm/revision/%zz"} {
		t.Run(p, func(t *testing.T) {
			if got, ok := parseAPI(p); ok {
				t.Errorf("parseAPI(%q) = %+v, want no project call", p, got)
			}
		})
	}
}

func TestAFileNamesItsProjectRevisionAndPath(t *testing.T) {
	for p, want := range map[string]fileRoute{
		"acme/llm/resolve/main/config.json":                     {project: project{"models", "acme/llm"}, rev: "main", path: "config.json"},
		"gpt2/resolve/" + hubSHA + "/onnx/model.bin":            {project: project{"models", "gpt2"}, rev: hubSHA, path: "onnx/model.bin"},
		"datasets/acme/set/resolve/v1/data/a.parquet":           {project: project{"datasets", "acme/set"}, rev: "v1", path: "data/a.parquet"},
		"datasets/acme/set/resolve/refs%2Fpr%2F1/a%20b.parquet": {project: project{"datasets", "acme/set"}, rev: "refs/pr/1", path: "a b.parquet"},
	} {
		t.Run(p, func(t *testing.T) {
			if got, ok := parseResolve(p); !ok || got != want {
				t.Errorf("parseResolve(%q) = %+v, %v; want %+v", p, got, ok, want)
			}
		})
	}
	for _, p := range []string{"acme/llm/resolve/main", "acme/llm/resolve/main/../secret", "acme/llm/blob/main/a", "a/b/c/resolve/main/x", "api/x/resolve/main/a"} {
		t.Run(p, func(t *testing.T) {
			if got, ok := parseResolve(p); ok {
				t.Errorf("parseResolve(%q) = %+v, want none", p, got)
			}
		})
	}
}

func TestALFSBatchAndAXetAddressNameTheirProject(t *testing.T) {
	for p, want := range map[string]project{"acme/llm.git/info/lfs/objects/batch": {"models", "acme/llm"}, "datasets/set.git/info/lfs/objects/batch": {"datasets", "set"}} {
		if got, ok := parseLFSBatch(p); !ok || got != want {
			t.Errorf("parseLFSBatch(%q) = %+v, %v; want %+v", p, got, ok, want)
		}
	}
	for _, p := range []string{"a/b/c.git/info/lfs/objects/batch", "../x.git/info/lfs/objects/batch", "acme/llm/info/lfs/objects/batch"} {
		if _, ok := parseLFSBatch(p); ok {
			t.Errorf("parseLFSBatch(%q) reads a project", p)
		}
	}
	if p, rev, call, ok := parseXetScope("models/acme/llm@main/v2/reconstructions/ab"); !ok || p != (project{"models", "acme/llm"}) || rev != "main" || call != "v2/reconstructions/ab" {
		t.Errorf("parseXetScope = %+v %q %q %v; want models/acme/llm, main, v2/reconstructions/ab", p, rev, call, ok)
	}
	for _, p := range []string{"models/acme/llm/v1/shards", "builds/acme@main/v1/shards", "models/a/b/c@main/v1/shards", "models/acme@../v1/shards"} {
		if _, _, _, ok := parseXetScope(p); ok {
			t.Errorf("parseXetScope(%q) reads a scope", p)
		}
	}
}

func TestOnlyWhatNamesARevisionByBranchOrTagIsFetchedAgain(t *testing.T) {
	for path, mutable := range map[string]bool{
		"api/models/acme/llm/revision/main":      true,
		"api/models/acme/llm/refs":               true,
		"api/models/acme/llm/tree/" + hubSHA:     false,
		"api/models/acme/llm/revision/" + hubSHA: false,
	} {
		if got := (Format{}).Mutable(path); got != mutable {
			t.Errorf("Mutable(%q) = %v, want %v", path, got, mutable)
		}
	}
	for path, reads := range map[string]bool{"/api/models/acme/llm/paths-info/main": true, "/api/models/acme/llm/commit/main": false, "/api/repos/create": false} {
		if got := (Format{}).Reads(httptest.NewRequest(http.MethodPost, path, nil)); got != reads {
			t.Errorf("Reads(POST %s) = %v, want %v", path, got, reads)
		}
	}
	if (Format{}).Reads(httptest.NewRequest(http.MethodGet, "/api/models/acme/llm/paths-info/main", nil)) {
		t.Error("a GET is said to read through a POST")
	}
}

func TestARangeAsksTheTermsHoldingItsBytes(t *testing.T) {
	type terms struct {
		first, last int
		offset      int64
		ok          bool
	}
	f := meta.XetFile{Size: 30, Terms: []meta.XetTerm{{Size: 10}, {Size: 10}, {Size: 10}}}
	for header, want := range map[string]terms{
		"":            {0, 3, 0, true},
		"bytes=0-9":   {0, 1, 0, true},
		"bytes=15-":   {1, 3, 5, true},
		"bytes=12-21": {1, 3, 2, true},
		"bytes=25-99": {2, 3, 5, true},
		"bytes=30-":   {},
		"bytes=5-2":   {},
		"bytes=-5":    {},
		"items=0-1":   {},
	} {
		var got terms
		if got.first, got.last, got.offset, got.ok = termsOf(f, header); !got.ok {
			got = terms{}
		}
		if got != want {
			t.Errorf("termsOf(%q) = %+v, want %+v", header, got, want)
		}
	}
}

func TestTheNextPageAndASignedAddressAreReadFromTheRemote(t *testing.T) {
	for header, want := range map[string]string{
		`<https://hub/api/x?cursor=2>; rel="next"`:                 "https://hub/api/x?cursor=2",
		`<https://hub/a>; rel="prev", <https://hub/b>; rel="next"`: "https://hub/b",
		`<https://hub/a>; rel="prev"`:                              "",
		"":                                                         "",
	} {
		if got := nextLink(header); got != want {
			t.Errorf("nextLink(%q) = %q, want %q", header, got, want)
		}
	}
	if got, want := redact("https://cdn.example/xorbs/ab?Signature=secret&Expires=1"), "https://cdn.example/xorbs/ab"; got != want {
		t.Errorf("redact = %q, want %q", got, want)
	}
	if got, want := escapePath("dir with space/a#b.bin"), "dir%20with%20space/a%23b.bin"; got != want {
		t.Errorf("escapePath = %q, want %q", got, want)
	}
}
