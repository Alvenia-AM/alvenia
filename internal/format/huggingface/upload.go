// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

// maxCommitLine bounds a line of a commit: a file sent inline, under lfsThreshold, in base64.
const maxCommitLine = 4 * lfsThreshold

// maxPreupload bounds the files asked about at once, as the client asks 256 at a time.
const maxPreupload = 1000

var validOID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// writable refuses a write to a repository other than a hosted one.
func (h hub) writable() error {
	if h.repo.Type != meta.Hosted {
		return fmt.Errorf("upload to %s repository %s: %w", h.repo.Type, h.repo.Name, core.ErrReadOnly)
	}
	return nil
}

// preupload tells the client how to send each file: inline in the commit when small, else through Git LFS or
// Xet, whichever the client has; a large file the branch already holds is named by its SHA-256, so the client
// skips it when unchanged.
func (h hub) preupload(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	if err := h.writable(); err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	var body struct {
		Files []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		h.svc.BadBody(w, r, "preupload request", err)
		return
	}
	if len(body.Files) > maxPreupload {
		h.fail(w, r, fmt.Errorf("%w: more than %d files at once", core.ErrBadPath, maxPreupload), "")
		return
	}
	held := map[string]entry{}
	commitOid := ""
	if v, err := h.hostedView(r.Context(), route.project, route.rev); err == nil {
		commitOid = v.hash
		for _, f := range v.files {
			held[f.Path] = f
		}
	} else if !errors.Is(err, core.ErrNotFound) {
		h.svc.WriteError(w, r, err)
		return
	}
	type mode struct {
		Path         string `json:"path"`
		UploadMode   string `json:"uploadMode"`
		ShouldIgnore bool   `json:"shouldIgnore"`
		Oid          string `json:"oid,omitempty"`
	}
	files := make([]mode, len(body.Files))
	for i, f := range body.Files {
		files[i] = mode{Path: f.Path, UploadMode: "regular"}
		if f.Size >= lfsThreshold {
			files[i].UploadMode = "lfs"
			if e, ok := held[f.Path]; ok && e.LFS != nil {
				files[i].Oid = e.LFS.Oid
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "commitOid": commitOid})
}

// operation is a line of a commit: its key says what it does, its value to what.
type operation struct {
	Key   string `json:"key"`
	Value struct {
		Summary      string `json:"summary"`
		Description  string `json:"description"`
		ParentCommit string `json:"parentCommit"`
		Path         string `json:"path"`
		Content      string `json:"content"`
		Encoding     string `json:"encoding"`
		Algo         string `json:"algo"`
		Oid          string `json:"oid"`
	} `json:"value"`
}

// commit records a revision of a branch from the lines of its request: a header, then files added inline, files
// uploaded first through Git LFS or Xet and named by their SHA-256 or Xet hash, and files or folders deleted.
func (h hub) commit(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	if err := h.writable(); err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	if r.URL.Query().Get("create_pr") == "1" {
		h.fail(w, r, fmt.Errorf("%w: pull requests are not served", core.ErrBadPath), "")
		return
	}
	if isHash(route.rev) || !segment.MatchString(route.rev) {
		h.fail(w, r, fmt.Errorf("%w: a commit goes to a branch, not %q", core.ErrBadPath, route.rev), "RevisionNotFound")
		return
	}
	readable, err := h.svc.ReadableBy(r)
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	req := core.CommitRequest{Project: route.project.String(), Branch: route.rev, Create: route.rev == "main", Readable: readable}
	if route.rev == "main" {
		req.Mirror = route.project.mirror()
	}
	lines := bufio.NewScanner(r.Body)
	lines.Buffer(make([]byte, 64<<10), maxCommitLine)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		var op operation
		if err := json.Unmarshal(lines.Bytes(), &op); err != nil {
			h.svc.BadBody(w, r, "commit", err)
			return
		}
		if op.Key == "header" {
			req.Message = strings.TrimSpace(op.Value.Summary + "\n\n" + op.Value.Description)
			req.Parent = op.Value.ParentCommit
			continue
		}
		change, err := h.change(r, op)
		if err != nil {
			h.fail(w, r, err, "")
			return
		}
		req.Changes = append(req.Changes, change)
	}
	if err := lines.Err(); err != nil {
		h.svc.BadBody(w, r, "commit", err)
		return
	}
	rev, err := h.svc.Commit(r.Context(), h.repo, req)
	if err != nil {
		h.fail(w, r, err, "RevisionNotFound")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"commitUrl": h.endpoint(r) + "/" + route.project.urlPrefix() + "/commit/" + rev.Hash, "commitOid": rev.Hash, "success": true, "pullRequestUrl": nil,
	})
}

// change reads an operation of a commit other than its header, storing a file sent inline.
func (h hub) change(
	r *http.Request,
	op operation,
) (meta.FileChange, error) {
	path, err := core.CleanPath(strings.Trim(op.Value.Path, "/"))
	if err != nil {
		return meta.FileChange{}, err
	}
	switch op.Key {
	case "deletedFile":
		return meta.FileChange{Path: path, Delete: true}, nil
	case "deletedFolder":
		return meta.FileChange{Path: path, DeleteFolder: true}, nil
	case "file":
		if op.Value.Encoding != "base64" {
			return meta.FileChange{}, fmt.Errorf("%w: %s sent as %q, not base64", core.ErrBadPath, path, op.Value.Encoding)
		}
		content, err := base64.StdEncoding.DecodeString(op.Value.Content)
		if err != nil {
			return meta.FileChange{}, fmt.Errorf("%w: %s: %v", core.ErrBadPath, path, err)
		}
		info, err := h.svc.PutContent(r.Context(), h.repo, bytes.NewReader(content), "")
		if err != nil {
			return meta.FileChange{}, err
		}
		return meta.FileChange{Path: path, Digest: info.Digest, Size: info.Size}, nil
	case "lfsFile":
		digest, err := h.uploaded(r, op.Value.Algo, op.Value.Oid)
		if err != nil {
			return meta.FileChange{}, fmt.Errorf("%s: %w", path, err)
		}
		size, err := h.svc.ContentSize(r.Context(), h.repo, digest)
		if err != nil {
			return meta.FileChange{}, fmt.Errorf("%s: %w", path, err)
		}
		return meta.FileChange{Path: path, Digest: digest, Size: size}, nil
	default:
		return meta.FileChange{}, fmt.Errorf("%w: a commit operation %q", core.ErrBadPath, op.Key)
	}
}

// uploaded is the SHA-256 of content uploaded first, named by its SHA-256 or by its Xet hash.
func (h hub) uploaded(
	r *http.Request,
	algo string,
	oid string,
) (blob.Digest, error) {
	switch algo {
	case "sha256":
		if !validOID.MatchString(oid) {
			return "", fmt.Errorf("%w: the SHA-256 %q", core.ErrBadPath, oid)
		}
		return blob.Digest(oid), nil
	case "xet":
		hash, err := xet.ParseHash(oid)
		if err != nil {
			return "", fmt.Errorf("%w: the Xet hash %q", core.ErrBadPath, oid)
		}
		rec, err := h.svc.XetFileDigest(r.Context(), h.repo, hash)
		if err != nil {
			return "", err
		}
		return rec, nil
	default:
		return "", fmt.Errorf("%w: files named by %q", core.ErrBadPath, algo)
	}
}

// lfsBatch answers a Git LFS batch of uploads: each object the repository lacks gets an address taking its
// upload for a few minutes without credentials, as the client sends none there; an object it holds gets none,
// and the client skips it.
func (h hub) lfsBatch(
	w http.ResponseWriter,
	r *http.Request,
	_ project,
) {
	if err := h.writable(); err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	var body struct {
		Operation string `json:"operation"`
		Objects   []struct {
			Oid  string `json:"oid"`
			Size int64  `json:"size"`
		} `json:"objects"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		h.svc.BadBody(w, r, "LFS batch", err)
		return
	}
	if body.Operation != "upload" {
		h.fail(w, r, fmt.Errorf("%w: a batch to %s; downloads go through resolve", core.ErrBadPath, body.Operation), "")
		return
	}
	// An object counts as held only when the client may name it in a commit: held elsewhere in the blob store,
	// it must still be uploaded, or the answer would tell that content exists there.
	readable, err := h.svc.ReadableBy(r)
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	type object struct {
		Oid           string         `json:"oid"`
		Size          int64          `json:"size"`
		Authenticated bool           `json:"authenticated"`
		Actions       map[string]any `json:"actions,omitempty"`
		Error         map[string]any `json:"error,omitempty"`
	}
	objects := make([]object, len(body.Objects))
	for i, o := range body.Objects {
		objects[i] = object{Oid: o.Oid, Size: o.Size, Authenticated: true}
		if !validOID.MatchString(o.Oid) {
			objects[i].Error = map[string]any{"code": http.StatusUnprocessableEntity, "message": "not a SHA-256"}
			continue
		}
		held, err := h.svc.Possesses(r.Context(), h.repo, blob.Digest(o.Oid), readable)
		if err != nil {
			h.svc.WriteError(w, r, err)
			return
		}
		if !held {
			objects[i].Actions = map[string]any{"upload": map[string]any{"href": h.svc.SignedUploadURL(r, h.repo, lfsObjects+o.Oid), "expires_in": 600}}
		}
	}
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	_ = json.NewEncoder(w).Encode(map[string]any{"transfer": "basic", "objects": objects})
}

// lfsObject takes the upload of an object, kept only if it hashes to its name, until a commit names it.
func (h hub) lfsObject(
	w http.ResponseWriter,
	r *http.Request,
	oid string,
) {
	if r.Method != http.MethodPut || !validOID.MatchString(oid) {
		http.NotFound(w, r)
		return
	}
	if err := h.writable(); err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	if _, err := h.svc.PutContent(r.Context(), h.repo, r.Body, blob.Digest(oid)); err != nil {
		h.fail(w, r, err, "")
		return
	}
	w.WriteHeader(http.StatusOK)
}
