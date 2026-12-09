// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// RoutePrefix is where repositories are served: /repository/<organization>/<name>/<path>.
const RoutePrefix = "/repository/"

// Address is the path of a repository, relative to the server, its clients use.
func Address(
	org string,
	repo string,
) string {
	return RoutePrefix + org + "/" + repo + "/"
}

// Router dispatches /repository/<organization>/<name>/... to the format of the named repository.
func (s *Service) Router() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, after, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, RoutePrefix), "/")
		name, rest, _ := strings.Cut(after, "/")
		s.Dispatch(w, r, org, name, rest, "")
	})
}

// Dispatch authorizes r on the repository name of the organization org and hands it to the repository's
// format, with the request path made relative to the repository. A non-empty format restricts the
// repositories reachable.
func (s *Service) Dispatch(
	w http.ResponseWriter,
	r *http.Request,
	org string,
	name string,
	rest string,
	format string,
) {
	repo, err := s.repository(r.Context(), org, name)
	if errors.Is(err, meta.ErrNotFound) || (err == nil && format != "" && repo.Format != format) {
		http.Error(w, "repository not found", http.StatusNotFound)
		return
	}
	if err != nil {
		s.WriteError(w, r, err)
		return
	}
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if err := s.authz.Authorize(r, repo, write); err != nil {
		s.WriteError(w, r, err)
		return
	}
	f, ok := s.formats[repo.Format]
	if !ok {
		s.WriteError(w, r, errors.New("repository "+repo.Name+" has unsupported format "+repo.Format))
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + rest
	r2.URL.RawPath = ""
	f.Handler(repo, s).ServeHTTP(w, r2)
}

// repository finds the repository name of the organization slug org.
func (s *Service) repository(
	ctx context.Context,
	org string,
	name string,
) (meta.Repository, error) {
	o, err := s.db.OrganizationBySlug(ctx, org)
	if err != nil {
		return meta.Repository{}, err
	}
	return s.db.RepositoryByName(ctx, o.ID, name)
}

// FileHandler serves a format that addresses assets by path: GET and HEAD read the asset at the
// request path, DELETE removes it, and PUT goes to deploy, which applies the format's own rules.
func (s *Service) FileHandler(
	repo meta.Repository,
	deploy func(w http.ResponseWriter, r *http.Request, path string),
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := CleanPath(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			s.WriteError(w, r, err)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			c, err := s.Get(r.Context(), repo, p)
			if err != nil {
				s.WriteError(w, r, err)
				return
			}
			s.ServeContent(w, r, c)
		case http.MethodPut:
			deploy(w, r, p)
		case http.MethodDelete:
			if err := s.Delete(r.Context(), repo, p); err != nil {
				s.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT, DELETE")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

// WriteError answers err with its HTTP status; an unexpected error is logged and hidden from the client.
func (s *Service) WriteError(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	switch {
	case errors.Is(err, ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ErrReadOnly):
		http.Error(w, err.Error(), http.StatusMethodNotAllowed)
	case errors.Is(err, ErrRemote):
		s.logger.Warn("remote failed", "method", r.Method, "path", r.URL.Path, "error", err)
		http.Error(w, "remote repository failed", http.StatusBadGateway)
	case errors.Is(err, ErrBadPath):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Basic realm="alvenia"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
	case errors.Is(err, ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		s.logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// ServeContent writes c with its type, size and digest as ETag, and closes it.
// A seekable body also answers range and conditional requests.
func (s *Service) ServeContent(
	w http.ResponseWriter,
	r *http.Request,
	c Content,
) {
	defer func() {
		_ = c.Body.Close()
	}()
	w.Header().Set("Content-Type", c.Asset.ContentType)
	w.Header().Set("ETag", `"`+string(c.Asset.Digest)+`"`)
	if rs, ok := c.Body.(io.ReadSeeker); ok {
		http.ServeContent(w, r, "", c.Asset.CreatedAt, rs)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(c.Asset.Size, 10))
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, c.Body); err != nil {
		s.logger.Warn("response interrupted", "path", r.URL.Path, "error", err)
	}
}
