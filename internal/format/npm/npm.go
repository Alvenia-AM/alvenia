// SPDX-License-Identifier: EUPL-1.2

// Package npm serves the npm registry protocol that npm, pnpm and yarn install from and publish to.
//
// A package document (the packument) is stored at the package's own path and a
// tarball at <package>/-/<file>.tgz, the layout of registry.npmjs.org, so a proxy
// fetches both from its remote under the same paths. Tarballs never change once
// published; a packument does at every release, so a proxy revalidates it after
// the repository's metadata max age.
//
// Tarball URLs inside a packument are rewritten when it is served, to point at
// the repository the client asked, so a client installing through a group or a
// proxy downloads through it as well. A publication adds versions to the stored
// packument and refuses to replace a version that exists, as npm does.
package npm

import (
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Format is the npm format.
type Format struct{}

var (
	_ core.Format = Format{}
	_ core.Reader = Format{}
)

func (Format) Name() string {
	return "npm"
}

// MaxUpload bounds a publication, its tarball sent in base64.
func (Format) MaxUpload() int64 {
	return 256 << 20
}

// Mutable is true for a packument, false for a tarball.
func (Format) Mutable(
	p string,
) bool {
	return !strings.Contains(p, "/-/")
}

// request is a path of the protocol: a packument or one of the package's tarballs, followed by -rev/<rev> when
// npm unpublish changes or deletes it.
type request struct {
	Package string
	// Tarball is the file name under <package>/-/, empty for the packument.
	Tarball string
	Rev     bool
}

// parseRequest splits a path into the package name, scoped or not, the tarball file and a trailing revision.
func parseRequest(
	p string,
) (request, bool) {
	segs := strings.Split(p, "/")
	n := 1
	if strings.HasPrefix(segs[0], "@") {
		n = 2
	}
	if len(segs) < n || !validName(strings.Join(segs[:n], "/")) {
		return request{}, false
	}
	req := request{Package: strings.Join(segs[:n], "/")}
	rest := segs[n:]
	// npm names the revision it read; the package's lock, not a revision, orders the changes.
	if len(rest) >= 2 && rest[len(rest)-2] == "-rev" {
		req.Rev, rest = true, rest[:len(rest)-2]
	}
	switch {
	case len(rest) == 0:
		return req, true
	case len(rest) == 2 && rest[0] == "-" && strings.HasSuffix(rest[1], ".tgz"):
		req.Tarball = rest[1]
		return req, true
	default:
		return request{}, false
	}
}

// parseDistTags splits package/<package>/dist-tags[/<tag>] into the package and the tag.
func parseDistTags(
	p string,
) (string, string, bool) {
	segs := strings.Split(strings.TrimPrefix(p, "package/"), "/")
	n := 1
	if strings.HasPrefix(segs[0], "@") {
		n = 2
	}
	if !strings.HasPrefix(p, "package/") || len(segs) < n+1 || len(segs) > n+2 || segs[n] != "dist-tags" {
		return "", "", false
	}
	pkg := strings.Join(segs[:n], "/")
	tag := ""
	if len(segs) == n+2 {
		tag = segs[n+1]
		if tag == "" {
			return "", "", false
		}
	}
	return pkg, tag, validName(pkg)
}

// validName accepts the package names npm accepts: lowercase, optionally scoped, URL-safe.
func validName(
	name string,
) bool {
	local := name
	if scope, rest, ok := strings.Cut(name, "/"); ok {
		if !strings.HasPrefix(scope, "@") || len(scope) < 2 || !validPart(scope[1:]) {
			return false
		}
		local = rest
	}
	return validPart(local) && len(name) <= 214
}

func validPart(
	s string,
) bool {
	if s == "" || s[0] == '.' || s[0] == '_' {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && !strings.ContainsRune("-._~", c) {
			return false
		}
	}
	return true
}

// Reads is true for npm audit, which posts the dependencies to check.
func (Format) Reads(
	r *http.Request,
) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/"+auditPath
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == auditPath && r.Method == http.MethodPost {
			audit(w, r, repo, svc)
			return
		}
		if pkg, tag, ok := parseDistTags(strings.TrimPrefix(p, "-/")); ok && strings.HasPrefix(p, "-/") {
			serveDistTags(w, r, repo, svc, pkg, tag)
			return
		}
		req, ok := parseRequest(p)
		if !ok {
			http.NotFound(w, r)
			return
		}
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case read && !req.Rev && req.Tarball != "":
			c, err := svc.Stream(r.Context(), repo, req.Package+"/-/"+req.Tarball)
			if err != nil {
				svc.WriteError(w, r, err)
				return
			}
			svc.ServeContent(w, r, c)
		case read && !req.Rev:
			servePackument(w, r, repo, svc, req.Package)
		case r.Method == http.MethodPut && req.Tarball == "":
			publish(w, r, repo, svc, req.Package)
		case r.Method == http.MethodDelete && req.Rev && req.Tarball == "":
			change(w, r, repo, svc, req.Package, nil)
		case r.Method == http.MethodDelete && req.Rev:
			deleteTarball(w, r, repo, svc, req)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
