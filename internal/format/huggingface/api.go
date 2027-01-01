// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// lfsThreshold is the size from which a file goes through Git LFS or Xet rather than inline in a commit, and is
// listed with its SHA-256 as a large file.
const lfsThreshold = 1 << 20

// pointerSize is the size of the Git LFS pointer a large file stands for, which the client reads and ignores.
const pointerSize = 134

// treePage bounds a page of a tree listing, as the Hub does.
const treePage = 1000

// entry is a file of a revision or one of its folders, as the Hub lists them.
type entry struct {
	Type    string   `json:"type"`
	Oid     string   `json:"oid"`
	Size    int64    `json:"size"`
	Path    string   `json:"path"`
	LFS     *lfsInfo `json:"lfs,omitempty"`
	XetHash string   `json:"xetHash,omitempty"`
}

type lfsInfo struct {
	Oid         string `json:"oid"`
	Size        int64  `json:"size"`
	PointerSize int    `json:"pointerSize"`
}

// digest is the SHA-256 of a file's content when the listing knows it: its LFS id.
func (e entry) digest() blob.Digest {
	if e.LFS != nil {
		return blob.Digest(e.LFS.Oid)
	}
	return ""
}

// view is a revision of a project as a repository of the format holds it, its files sorted by path.
type view struct {
	// holder is the repository holding it, itself or a member of a group.
	holder  meta.Repository
	project project
	hash    string
	created time.Time
	files   []entry
	// info is what the remote said of the revision, for a proxy, served as it is.
	info []byte
}

// view returns the revision rev of p that the repository holds, or the first member of a group holding it.
func (h hub) view(
	ctx context.Context,
	p project,
	rev string,
) (view, error) {
	var v view
	// FirstLeaf answers a generic miss: the one a member gave says whether the project or the revision is missing.
	var missing error
	err := h.svc.FirstLeaf(ctx, h.repo, func(leaf meta.Repository) error {
		var err error
		if leaf.Type == meta.Proxy {
			v, err = proxyHub{hub{repo: leaf, svc: h.svc}}.view(ctx, p, rev)
		} else {
			v, err = hub{repo: leaf, svc: h.svc}.hostedView(ctx, p, rev)
		}
		if errors.Is(err, core.ErrNotFound) && (missing == nil || errors.Is(missing, errNoProject)) {
			missing = err
		}
		return err
	})
	if errors.Is(err, core.ErrNotFound) && missing != nil {
		return view{}, missing
	}
	return v, err
}

// hostedView reads the revision rev of p from the revisions of the repository.
func (h hub) hostedView(
	ctx context.Context,
	p project,
	rev string,
) (view, error) {
	r, err := h.svc.Revision(ctx, h.repo, p.String(), rev)
	if errors.Is(err, core.ErrNotFound) {
		refs, refsErr := h.svc.Refs(ctx, h.repo, p.String())
		if refsErr != nil {
			return view{}, refsErr
		}
		if len(refs) == 0 {
			return view{}, fmt.Errorf("%w %s: %w", errNoProject, p, core.ErrNotFound)
		}
	}
	if err != nil {
		return view{}, err
	}
	// Every file: a view answers the revision's information, its tree and its paths from the whole list, as a
	// proxy's does from the tree of its remote.
	files, err := h.svc.RevisionFiles(ctx, r, "", "", math.MaxInt32)
	if err != nil {
		return view{}, err
	}
	digests := make([]blob.Digest, len(files))
	for i, f := range files {
		digests[i] = f.Digest
	}
	hashes, err := h.svc.XetHashes(ctx, h.repo, digests)
	if err != nil {
		return view{}, err
	}
	v := view{holder: h.repo, project: p, hash: r.Hash, created: r.CreatedAt, files: make([]entry, len(files))}
	for i, f := range files {
		v.files[i] = fileEntry(f, hashes[f.Digest])
	}
	return v, nil
}

// fileEntry lists f: a large file, or one held as a Xet file, with its SHA-256 as its LFS id.
func fileEntry(
	f meta.RevisionFile,
	xetHash meta.XetHash,
) entry {
	e := entry{Type: "file", Oid: string(f.Digest), Size: f.Size, Path: f.Path, XetHash: string(xetHash)}
	if f.Size >= lfsThreshold || xetHash != "" {
		e.LFS = &lfsInfo{Oid: string(f.Digest), Size: f.Size, PointerSize: pointerSize}
	}
	return e
}

// file returns the file of v at path, or ErrNotFound.
func (v view) file(
	path string,
) (entry, error) {
	i := sort.Search(len(v.files), func(i int) bool {
		return v.files[i].Path >= path
	})
	if i < len(v.files) && v.files[i].Path == path {
		return v.files[i], nil
	}
	return entry{}, fmt.Errorf("%s at %s of %s: %w", path, v.hash, v.project, core.ErrNotFound)
}

// listing is what lies under dir, empty for the root: its files and folders, or, recursively, everything under
// it; a folder comes before what it holds. It reports false when dir is neither a folder nor the root.
func (v view) listing(
	dir string,
	recursive bool,
) ([]entry, bool) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	var out []entry
	seen := map[string]bool{}
	folder := func(p string) {
		if !seen[p] {
			seen[p] = true
			out = append(out, entry{Type: "directory", Path: p})
		}
	}
	found := dir == ""
	for _, f := range v.files {
		rel, ok := strings.CutPrefix(f.Path, prefix)
		if !ok {
			continue
		}
		found = true
		parts := strings.Split(rel, "/")
		if !recursive {
			if len(parts) > 1 {
				folder(prefix + parts[0])
			} else {
				out = append(out, f)
			}
			continue
		}
		for i := 1; i < len(parts); i++ {
			folder(prefix + strings.Join(parts[:i], "/"))
		}
		out = append(out, f)
	}
	return out, found
}

func (h hub) api(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	switch route.action {
	case "revision":
		h.revisionInfo(w, r, route)
	case "tree":
		h.tree(w, r, route)
	case "paths-info":
		h.pathsInfo(w, r, route)
	case "refs":
		h.refs(w, r, route)
	case "branch", "tag":
		h.ref(w, r, route)
	case "preupload":
		h.preupload(w, r, route)
	case "commit":
		h.commit(w, r, route)
	case "xet-read-token":
		h.xetToken(w, r, route, false)
	case "xet-write-token":
		h.xetToken(w, r, route, true)
	}
}

// sibling is a file as the information on a revision lists it.
type sibling struct {
	Filename string `json:"rfilename"`
	Size     int64  `json:"size"`
	BlobID   string `json:"blobId"`
}

// revisionInfo answers the information on a revision: a proxy's remote said it, else it is made from the
// revision and its files.
func (h hub) revisionInfo(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	v, err := h.view(r.Context(), route.project, route.rev)
	if err != nil {
		h.fail(w, r, err, revisionCode(err))
		return
	}
	if v.info == nil && v.holder.Type == meta.Proxy {
		if v.info, err = (proxyHub{hub{repo: v.holder, svc: h.svc}}).remoteJSON(r.Context(), apiPath(route.project, "revision", v.hash)); err != nil {
			h.fail(w, r, err, "RevisionNotFound")
			return
		}
	}
	if v.info != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(v.info)
		return
	}
	siblings := []sibling{}
	for _, f := range v.files {
		siblings = append(siblings, sibling{Filename: f.Path, Size: f.Size, BlobID: f.Oid})
	}
	namespace, _, _ := strings.Cut(route.project.id, "/")
	info := map[string]any{
		"_id": v.hash, "id": route.project.id, "author": namespace, "sha": v.hash, "private": false, "disabled": false, "gated": false,
		"lastModified": v.created.UTC().Format(time.RFC3339), "createdAt": v.created.UTC().Format(time.RFC3339),
		"tags": []string{}, "downloads": 0, "likes": 0, "siblings": siblings,
	}
	if route.project.kind == "models" {
		info["modelId"] = route.project.id
	}
	writeJSON(w, http.StatusOK, info)
}

// errNoProject refuses a request on a project no repository holds.
var errNoProject = errors.New("no project")

// revisionCode is the Hub's code of err: a missing project, else a missing revision.
func revisionCode(
	err error,
) string {
	if errors.Is(err, errNoProject) {
		return "RepoNotFound"
	}
	return "RevisionNotFound"
}

// tree lists a revision's files and folders under a folder, a page at a time, the next linked as the Hub does.
func (h hub) tree(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	v, err := h.view(r.Context(), route.project, route.rev)
	if err != nil {
		h.fail(w, r, err, revisionCode(err))
		return
	}
	q := r.URL.Query()
	list, ok := v.listing(strings.Trim(route.rest, "/"), q.Get("recursive") == "true" || q.Get("recursive") == "True")
	if !ok {
		notFound(w, "EntryNotFound", route.rest+" is not a folder of "+v.hash)
		return
	}
	offset, _ := strconv.Atoi(q.Get("cursor"))
	if offset < 0 || offset > len(list) {
		offset = len(list)
	}
	end := min(offset+treePage, len(list))
	if end < len(list) {
		next := *r.URL
		nq := next.Query()
		nq.Set("cursor", strconv.Itoa(end))
		next.RawQuery = nq.Encode()
		w.Header().Set("Link", "<"+h.endpoint(r)+"/"+strings.TrimPrefix(next.EscapedPath(), "/")+"?"+next.RawQuery+`>; rel="next"`)
	}
	page := list[offset:end]
	if page == nil {
		page = []entry{}
	}
	writeJSON(w, http.StatusOK, page)
}

// pathsInfo answers the files and folders of a revision at the paths asked, those it lacks left out.
func (h hub) pathsInfo(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	if err := r.ParseForm(); err != nil {
		h.svc.BadBody(w, r, "paths", err)
		return
	}
	v, err := h.view(r.Context(), route.project, route.rev)
	if err != nil {
		h.fail(w, r, err, revisionCode(err))
		return
	}
	out := []entry{}
	for _, p := range r.PostForm["paths"] {
		p = strings.Trim(p, "/")
		if f, err := v.file(p); err == nil {
			out = append(out, f)
		} else if _, ok := v.listing(p, false); ok && p != "" {
			out = append(out, entry{Type: "directory", Path: p})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// refInfo is a branch or a tag as the Hub lists them.
type refInfo struct {
	Name   string `json:"name"`
	Ref    string `json:"ref"`
	Target string `json:"targetCommit"`
}

// refs lists the branches and tags of a project.
func (h hub) refs(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	var body []byte
	err := h.svc.FirstLeaf(r.Context(), h.repo, func(leaf meta.Repository) error {
		var err error
		if leaf.Type == meta.Proxy {
			body, err = proxyHub{hub{repo: leaf, svc: h.svc}}.remoteJSON(r.Context(), apiPath(route.project, "refs", ""))
			return err
		}
		refs, err := h.svc.Refs(r.Context(), leaf, route.project.String())
		if err != nil {
			return err
		}
		if len(refs) == 0 {
			return fmt.Errorf("project %s: %w", route.project, core.ErrNotFound)
		}
		out := map[string][]refInfo{"branches": {}, "tags": {}, "converts": {}}
		for _, ref := range refs {
			if ref.Kind == meta.Tag {
				out["tags"] = append(out["tags"], refInfo{Name: ref.Name, Ref: "refs/tags/" + ref.Name, Target: ref.Hash})
			} else {
				out["branches"] = append(out["branches"], refInfo{Name: ref.Name, Ref: "refs/heads/" + ref.Name, Target: ref.Hash})
			}
		}
		body, err = json.Marshal(out)
		return err
	})
	if err != nil {
		h.fail(w, r, err, "RepoNotFound")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// ref creates a branch or a tag, or deletes one: a branch starts at the revision its request names, main by
// default, and a tag is made on the revision the address names.
func (h hub) ref(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
) {
	ctx := r.Context()
	kind := meta.Branch
	if route.action == "tag" {
		kind = meta.Tag
	}
	if !segment.MatchString(route.rev) || route.rest != "" {
		h.fail(w, r, fmt.Errorf("%w: a %s of a name without a slash", core.ErrBadPath, kind), "")
		return
	}
	switch r.Method {
	case http.MethodDelete:
		if err := h.svc.DeleteRef(ctx, h.repo, route.project.String(), kind, route.rev); err != nil {
			h.fail(w, r, err, "RevisionNotFound")
			return
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodPost:
		var body struct {
			StartingPoint string `json:"startingPoint"`
			Tag           string `json:"tag"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			h.svc.BadBody(w, r, "ref request", err)
			return
		}
		name, at := route.rev, body.StartingPoint
		if kind == meta.Tag {
			name, at = body.Tag, route.rev
		}
		if at == "" {
			at = "main"
		}
		if !segment.MatchString(name) {
			h.fail(w, r, fmt.Errorf("%w: a %s named %q", core.ErrBadPath, kind, name), "")
			return
		}
		if err := h.createRef(ctx, route.project, kind, name, at); err != nil {
			h.fail(w, r, err, "RevisionNotFound")
			return
		}
		w.WriteHeader(http.StatusOK)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// createRef makes the branch or tag name of p point at the revision at names, refusing a branch that exists.
func (h hub) createRef(
	ctx context.Context,
	p project,
	kind meta.RefKind,
	name string,
	at string,
) error {
	if h.repo.Type != meta.Hosted {
		return fmt.Errorf("a ref of %s repository %s: %w", h.repo.Type, h.repo.Name, core.ErrReadOnly)
	}
	rev, err := h.svc.Revision(ctx, h.repo, p.String(), at)
	if err != nil {
		return err
	}
	if kind == meta.Branch {
		if existing, err := h.svc.Revision(ctx, h.repo, p.String(), name); err == nil && !isHash(name) {
			return fmt.Errorf("%w: branch %s exists, at %s", core.ErrConflict, name, existing.Hash)
		}
	}
	return h.svc.SetRef(ctx, h.repo, p.String(), kind, name, rev.Hash)
}

// whoami names the caller as the Hub does, for the client to check its token and to find its namespace.
func (h hub) whoami(
	w http.ResponseWriter,
	r *http.Request,
) {
	name, err := h.svc.CallerName(r)
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"type": "user", "name": name, "fullname": name, "orgs": []any{}, "isPro": false,
		"auth": map[string]any{"type": "access_token", "accessToken": map[string]string{"displayName": "alvenia", "role": "write"}},
	})
}

// createRepo starts a project, in the caller's namespace when the request names no organization, with an empty
// first revision on main; a project that exists is a conflict, which the client may accept.
func (h hub) createRepo(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := h.svc.Authorize(r, h.repo, true); err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	var body struct {
		Name         string `json:"name"`
		Organization string `json:"organization"`
		Type         string `json:"type"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		h.svc.BadBody(w, r, "repository request", err)
		return
	}
	kind := map[string]string{"": "models", "model": "models", "dataset": "datasets", "space": "spaces"}[body.Type]
	namespace := body.Organization
	if namespace == "" {
		name, err := h.svc.CallerName(r)
		if err != nil {
			h.svc.WriteError(w, r, err)
			return
		}
		namespace = name
	}
	if kind == "" || !segment.MatchString(body.Name) || !segment.MatchString(namespace) || reserved[namespace] {
		h.fail(w, r, fmt.Errorf("%w: a repository %q of type %q", core.ErrBadPath, namespace+"/"+body.Name, body.Type), "")
		return
	}
	p := project{kind, namespace + "/" + body.Name}
	address := h.endpoint(r) + "/" + p.urlPrefix()
	refs, err := h.svc.Refs(r.Context(), h.repo, p.String())
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	// A project that has revisions is not started again; one started meanwhile refuses the first commit.
	if len(refs) == 0 {
		_, err = h.svc.Commit(r.Context(), h.repo, core.CommitRequest{Project: p.String(), Branch: "main", Message: "initial commit", Create: true, Mirror: p.mirror()})
	}
	if len(refs) > 0 || errors.Is(err, core.ErrNotFound) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "You already created this " + strings.TrimSuffix(kind, "s") + " repo", "url": address})
		return
	}
	if err != nil {
		h.fail(w, r, err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": address, "name": p.id})
}

// apiPath is the address of an API call on p, relative to the endpoint.
func apiPath(
	p project,
	action string,
	rev string,
) string {
	path := "api/" + p.kind + "/" + p.id + "/" + action
	if rev != "" {
		path += "/" + url.PathEscape(rev)
	}
	return path
}
