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

var _ core.Format = Format{}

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

// request is a path of the protocol: a packument or one of the package's tarballs.
type request struct {
	Package string
	// Tarball is the file name under <package>/-/, empty for the packument.
	Tarball string
}

// parseRequest splits a path into the package name, scoped or not, and the tarball file.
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
	switch rest := segs[n:]; {
	case len(rest) == 0:
		return req, true
	case len(rest) == 2 && rest[0] == "-" && strings.HasSuffix(rest[1], ".tgz"):
		req.Tarball = rest[1]
		return req, true
	default:
		return request{}, false
	}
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

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := parseRequest(strings.TrimPrefix(r.URL.Path, "/"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch {
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) && req.Tarball != "":
			c, err := svc.Get(r.Context(), repo, req.Package+"/-/"+req.Tarball)
			if err != nil {
				svc.WriteError(w, r, err)
				return
			}
			svc.ServeContent(w, r, c)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			servePackument(w, r, repo, svc, req.Package)
		case r.Method == http.MethodPut && req.Tarball == "":
			publish(w, r, repo, svc, req.Package)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
