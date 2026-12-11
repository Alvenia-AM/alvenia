// SPDX-License-Identifier: EUPL-1.2

// Package conan serves C and C++ package repositories by the Conan 2 protocol, whose every recipe and package
// lives in revisions: v2/conans/<name>/<version>/<user>/<channel>/revisions/<rrev>/files/<file>, and a binary
// package under .../revisions/<rrev>/packages/<package id>/revisions/<prev>/files/<file>.
//
// A hosted repository stores the files conan upload puts and computes from them the lists the client reads:
// latest, revisions and files, a revision's time being when its first file was stored. A proxy, of ConanCenter
// in the quick start, passes its remote's lists and files on. A group answers each list from the first of its
// repositories that holds the reference, and merges revision lists. A hosted revision's packages are listed
// without their settings, which stay in their conaninfo.txt.
package conan

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	conans = "v2/conans/"
	// timeLayout is how the Conan server writes a revision's time.
	timeLayout = "2006-01-02T15:04:05.000-0700"
)

// validSegment is what a reference's parts, revisions and package ids are made of.
var validSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,127}$`)

// Format is the Conan format.
type Format struct{}

var _ core.Format = Format{}

func (Format) Name() string {
	return "conan"
}

// Mutable is true for the lists, latest included: a revision's files never change.
func (Format) Mutable(
	p string,
) bool {
	return parse(p) != file
}

// kind is what a path under v2/conans/ asks for.
type kind int

const (
	invalid kind = iota
	latest
	revisions
	files
	search
	file
)

// parse tells what p asks for, checking each part of its reference: name, version, user, channel, then
// revisions/<rrev>, optionally packages/<id>/revisions/<prev>, then files, a file, latest, revisions or search.
func parse(
	p string,
) kind {
	rest, ok := strings.CutPrefix(p, conans)
	if !ok {
		return invalid
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 5 {
		return invalid
	}
	for _, s := range parts[:4] {
		if !validSegment.MatchString(s) {
			return invalid
		}
	}
	k, after := revisionPath(parts[4:])
	switch {
	case k != invalid || after == nil:
		return k
	case len(after) == 1 && after[0] == "search":
		return search
	case len(after) >= 3 && after[0] == "packages" && validSegment.MatchString(after[1]):
		k, _ = revisionPath(after[2:])
		return k
	default:
		return invalid
	}
}

// revisionPath reads tail, the path under a reference or a package: latest, revisions, or a revision's files
// or file. What follows a revision otherwise is returned for parse, as only a reference's has search and packages.
func revisionPath(
	tail []string,
) (kind, []string) {
	switch {
	case len(tail) == 1 && tail[0] == "latest":
		return latest, nil
	case len(tail) == 1 && tail[0] == "revisions":
		return revisions, nil
	case len(tail) < 3 || tail[0] != "revisions" || !validSegment.MatchString(tail[1]):
		return invalid, nil
	}
	after := tail[2:]
	switch {
	case len(after) == 1 && after[0] == "files":
		return files, nil
	case len(after) == 2 && after[0] == "files" && validSegment.MatchString(after[1]):
		return file, nil
	default:
		return invalid, after
	}
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	fileHandler := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case p == "v1/ping" && read:
			// Revisions are the only protocol served, as Conan 2 requires.
			w.Header().Set("X-Conan-Server-Capabilities", "revisions")
		case p == "v2/users/authenticate" && read:
			authenticate(w, r)
		case p == "v2/users/check_credentials" && read:
			if r.Header.Get("Authorization") == "" {
				http.Error(w, "no credentials", http.StatusUnauthorized)
			}
		default:
			switch k := parse(p); {
			case k == file:
				fileHandler.ServeHTTP(w, r)
			case k == invalid:
				http.NotFound(w, r)
			case !read:
				// A list is read only, as a file handler answers any other method.
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			default:
				serveList(w, r, repo, svc, p, k)
			}
		}
	})
}

// authenticate hands the token conan logs in with back as the one it sends from then on: Alvenia mints no
// credential of its own, so a password is refused.
func authenticate(
	w http.ResponseWriter,
	r *http.Request,
) {
	_, password, ok := r.BasicAuth()
	if !ok || !strings.HasPrefix(password, auth.TokenPrefix) {
		http.Error(w, "log in with an Alvenia token as the password: conan remote login <remote> <user> -p alv_...", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// A credential is kept by no cache on the way.
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(password))
}

// upload stores a file of a revision, the only path Handler passes it, once: the same content again is
// accepted, other content refused.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	u := core.Upload{Path: p, ContentType: "application/octet-stream", New: true}
	held, err := svc.AssetAt(r.Context(), repo, p)
	switch {
	case err == nil:
		// Sent again, as conan upload --force does, a file must be the same: proxies cache it for good.
		u.New, u.Digest = false, held.Digest
	case !errors.Is(err, core.ErrNotFound):
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, u, r.Body)
	switch {
	case errors.Is(err, core.ErrExists), errors.Is(err, core.ErrDigestMismatch):
		http.Error(w, "the files of a revision never change: "+p+" holds other content", http.StatusConflict)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// revision is a revision as the lists name it.
type revision struct {
	Revision string `json:"revision"`
	Time     string `json:"time"`
}

// writeJSON answers v, or nothing to a HEAD.
func writeJSON(
	w http.ResponseWriter,
	r *http.Request,
	v any,
) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// stamp writes t as the Conan server does.
func stamp(
	t time.Time,
) string {
	return t.UTC().Format(timeLayout)
}
