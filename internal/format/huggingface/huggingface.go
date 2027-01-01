// SPDX-License-Identifier: EUPL-1.2

// Package huggingface serves the Hugging Face Hub protocol that huggingface_hub and the libraries on it (transformers,
// datasets, vLLM) download models and datasets with and upload them to, HF_ENDPOINT naming the repository.
//
// An Alvenia repository holds many Hugging Face repositories, each a project such as models/acme/llm, versioned as
// Git versions it: a commit makes a revision, of a 40-digit hash, branches and tags name revisions, and each
// revision lists its files by the SHA-256 of their content. A hosted repository takes commits of small files
// inline, and of large ones uploaded first, through Git LFS or Xet, whichever the client has: the server answers
// lfs, which both accept. A proxy learns revisions from its remote, keeps their files as it serves them, and
// fetches Xet files through the Xet protocol, storing their chunks in xorbs of its own. A group answers with
// the first of its repositories holding the project. The branch main of each project is kept as the assets
// under its name, for the pages, the search and the statistics.
//
// Alvenia is the Xet service of its repositories: a client asks it for a token, one hour long and reaching the
// repository alone, then uploads xorbs and shards and asks how to rebuild a file, each range of a xorb it reads
// at an address signed for that range, as a xorb may also hold chunks of files of other repositories.
package huggingface

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Format is the Hugging Face format.
type Format struct{}

var (
	_ core.Format      = Format{}
	_ core.UploadSizer = Format{}
	_ core.Reader      = Format{}
	_ core.Fetcher     = Format{}
)

const (
	// xetPrefix starts the addresses of the Xet service of the repository.
	xetPrefix = "xet/"
	// lfsObjects starts the addresses Git LFS uploads an object to.
	lfsObjects = "lfs/objects/"
	// missingContent answers a commit naming content it may not name, whatever the reason.
	missingContent = "a file names content not uploaded first"
)

func (Format) Name() string {
	return "huggingface"
}

// MaxUpload is 50 GiB, a file of a large model uploaded whole through Git LFS; Xet uploads it in xorbs.
func (Format) MaxUpload() int64 {
	return 50 << 30
}

// Mutable is false for what a proxy keeps of a revision named by its hash, which never changes, and true for the
// rest: a branch or a tag moves on the remote, and the refs with them.
func (Format) Mutable(
	path string,
) bool {
	route, ok := parseAPI(path)
	return !ok || !isHash(route.rev)
}

// isHash reports whether rev is a revision hash, 40 hex digits, rather than a branch or a tag.
func isHash(
	rev string,
) bool {
	return revisionHash.MatchString(rev)
}

var revisionHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Reads is true for a POST that only asks, such as the information on paths.
func (Format) Reads(
	r *http.Request,
) bool {
	if r.Method != http.MethodPost {
		return false
	}
	route, ok := parseAPI(strings.TrimPrefix(r.URL.EscapedPath(), "/"))
	return ok && route.action == "paths-info"
}

// repoTypes are the kinds of Hugging Face repositories, as the API writes them.
var repoTypes = map[string]bool{"models": true, "datasets": true, "spaces": true}

// segment is a namespace, a name or a revision: no slash, no dot alone.
var segment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

// project names a Hugging Face repository: its kind, models, datasets or spaces, and its id, namespace/name.
type project struct {
	kind string
	id   string
}

// String is the project as revisions record it, such as models/acme/llm.
func (p project) String() string {
	return p.kind + "/" + p.id
}

// mirror is the prefix of the assets that keep the project's branch main.
func (p project) mirror() string {
	return p.String() + "/"
}

// urlPrefix is where the project's files are, relative to the endpoint: the id for a model, else its kind then it.
func (p project) urlPrefix() string {
	if p.kind == "models" {
		return p.id
	}
	return p.kind + "/" + p.id
}

// reserved are the first segments the routes take before a project's: a namespace, or a name alone, of them would
// be unreachable, as the Hub refuses them.
var reserved = map[string]bool{"api": true, "xet": true, "lfs": true, "datasets": true, "spaces": true}

// parseID reads a project's id from segs, namespace/name or a name alone, before the segment named by after.
func parseID(
	segs []string,
	after func(string) bool,
) (string, []string, bool) {
	if len(segs) == 0 || reserved[segs[0]] {
		return "", nil, false
	}
	if len(segs) >= 3 && after(segs[2]) && segment.MatchString(segs[0]) && segment.MatchString(segs[1]) {
		return segs[0] + "/" + segs[1], segs[2:], true
	}
	if len(segs) >= 2 && after(segs[1]) && segment.MatchString(segs[0]) {
		return segs[0], segs[1:], true
	}
	return "", nil, false
}

// unescapeAll reads each of segs, escaped as in a path, or reports false; a revision such as refs/pr/1 comes as
// one segment, its slashes escaped.
func unescapeAll(
	segs []string,
) ([]string, bool) {
	out := make([]string, len(segs))
	for i, s := range segs {
		unescaped, err := url.PathUnescape(s)
		if err != nil {
			return nil, false
		}
		out[i] = unescaped
	}
	return out, true
}

// validRev reports whether rev names a revision: a hash, or a branch or a tag whose slashes part segments.
func validRev(
	rev string,
) bool {
	for _, s := range strings.Split(rev, "/") {
		if !segment.MatchString(s) {
			return false
		}
	}
	return true
}

// apiRoute is a request of the Hub API on a project: /api/<kind>/<id>/<action>/<rev>/<rest>.
type apiRoute struct {
	project project
	action  string
	rev     string
	rest    string
}

// actions are the project API calls served, each followed by a revision but refs.
var actions = map[string]bool{
	"revision": true, "tree": true, "paths-info": true, "refs": true, "branch": true, "tag": true,
	"preupload": true, "commit": true, "xet-read-token": true, "xet-write-token": true,
}

// parseAPI reads p, a path relative to the repository as the client escaped it, as a call of the Hub API on a
// project; a project's bare information is its revision main.
func parseAPI(
	p string,
) (apiRoute, bool) {
	rest, ok := strings.CutPrefix(p, "api/")
	if !ok {
		return apiRoute{}, false
	}
	segs, ok := unescapeAll(strings.Split(rest, "/"))
	if !ok || len(segs) < 2 || !repoTypes[segs[0]] || reserved[segs[1]] {
		return apiRoute{}, false
	}
	kind := segs[0]
	// A name that is an action, such as refs, names the call on a project of one segment.
	if len(segs) == 3 && segment.MatchString(segs[1]) && segment.MatchString(segs[2]) && !actions[segs[2]] {
		return apiRoute{project: project{kind, segs[1] + "/" + segs[2]}, action: "revision", rev: "main"}, true
	}
	if len(segs) == 2 && segment.MatchString(segs[1]) {
		return apiRoute{project: project{kind, segs[1]}, action: "revision", rev: "main"}, true
	}
	id, tail, ok := parseID(segs[1:], func(s string) bool { return actions[s] })
	if !ok {
		return apiRoute{}, false
	}
	route := apiRoute{project: project{kind, id}, action: tail[0]}
	if len(tail) > 1 {
		route.rev = tail[1]
		if !validRev(route.rev) {
			return apiRoute{}, false
		}
	}
	if len(tail) > 2 {
		route.rest = strings.Join(tail[2:], "/")
	}
	return route, true
}

// fileRoute is a request for a file: /<prefix>/<id>/resolve/<rev>/<path>, the prefix datasets or spaces but for a
// model.
type fileRoute struct {
	project project
	rev     string
	path    string
}

// parseResolve reads p, a path relative to the repository as the client escaped it, as a request for a file.
func parseResolve(
	p string,
) (fileRoute, bool) {
	segs, ok := unescapeAll(strings.Split(p, "/"))
	if !ok {
		return fileRoute{}, false
	}
	kind := "models"
	if segs[0] == "datasets" || segs[0] == "spaces" {
		kind, segs = segs[0], segs[1:]
	}
	id, tail, ok := parseID(segs, func(s string) bool { return s == "resolve" })
	if !ok || len(tail) < 3 || !validRev(tail[1]) {
		return fileRoute{}, false
	}
	path, err := core.CleanPath(strings.Join(tail[2:], "/"))
	if err != nil {
		return fileRoute{}, false
	}
	return fileRoute{project: project{kind, id}, rev: tail[1], path: path}, true
}

// parseLFSBatch reads p as the Git LFS batch of a project: /<prefix>/<id>.git/info/lfs/objects/batch.
func parseLFSBatch(
	p string,
) (project, bool) {
	before, ok := strings.CutSuffix(p, ".git/info/lfs/objects/batch")
	if !ok {
		return project{}, false
	}
	kind := "models"
	if k, rest, ok := strings.Cut(before, "/"); ok && (k == "datasets" || k == "spaces") {
		kind, before = k, rest
	}
	segs := strings.Split(before, "/")
	for _, s := range segs {
		if !segment.MatchString(s) {
			return project{}, false
		}
	}
	if len(segs) != 1 && len(segs) != 2 {
		return project{}, false
	}
	return project{kind, before}, true
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	h := hub{repo: repo, svc: svc}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Escaped, as a revision such as refs/pr/1 comes with its slashes escaped, within one segment.
		p := strings.TrimPrefix(r.URL.EscapedPath(), "/")
		switch {
		case p == "api/whoami-v2":
			h.whoami(w, r)
		case p == "api/repos/create" && r.Method == http.MethodPost:
			h.createRepo(w, r)
		case strings.HasPrefix(p, "api/"):
			route, ok := parseAPI(p)
			if !ok {
				notFound(w, "RepoNotFound", "no such API call")
				return
			}
			h.api(w, r, route)
		case strings.HasPrefix(p, xetPrefix):
			h.xet(w, r, strings.TrimPrefix(p, xetPrefix))
		case strings.HasPrefix(p, lfsObjects):
			h.lfsObject(w, r, strings.TrimPrefix(p, lfsObjects))
		default:
			if proj, ok := parseLFSBatch(p); ok && r.Method == http.MethodPost {
				h.lfsBatch(w, r, proj)
				return
			}
			route, ok := parseResolve(p)
			if !ok {
				http.NotFound(w, r)
				return
			}
			h.resolve(w, r, route)
		}
	})
}

// hub serves the protocol for one repository.
type hub struct {
	repo meta.Repository
	svc  *core.Service
}

// endpoint is the address clients set as HF_ENDPOINT for the repository, without a trailing slash.
func (h hub) endpoint(
	r *http.Request,
) string {
	return core.BaseURL(r) + strings.TrimSuffix(core.Address(h.repo.Organization, h.repo.Name), "/")
}

// notFound answers 404 as the Hub does, code saying what is missing: RepoNotFound, RevisionNotFound or
// EntryNotFound, which the client turns into its own errors.
func notFound(
	w http.ResponseWriter,
	code string,
	message string,
) {
	w.Header().Set("X-Error-Code", code)
	w.Header().Set("X-Error-Message", message)
	writeJSON(w, http.StatusNotFound, map[string]string{"error": message})
}

// fail answers err as the Hub does for what the client tells apart, else as the service does.
func (h hub) fail(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	code string,
) {
	switch {
	case errors.Is(err, core.ErrNotFound):
		notFound(w, code, err.Error())
	case errors.Is(err, core.ErrConflict), errors.Is(err, core.ErrExists):
		w.Header().Set("X-Error-Message", err.Error())
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, core.ErrMissingContent):
		// One answer whatever is missing: its detail would name content, or tell what the blob store holds.
		w.Header().Set("X-Error-Message", missingContent)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": missingContent})
	case errors.Is(err, core.ErrMalformed), errors.Is(err, core.ErrDigestMismatch), errors.Is(err, core.ErrBadPath):
		w.Header().Set("X-Error-Message", err.Error())
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		h.svc.WriteError(w, r, err)
	}
}

func writeJSON(
	w http.ResponseWriter,
	status int,
	v any,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
