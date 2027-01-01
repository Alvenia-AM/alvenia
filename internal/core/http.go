// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// RoutePrefix is where repositories are served: /repository/<organization>/<name>/<path>.
const RoutePrefix = "/repository/"

// Address is the server-relative path, ending with a slash, under which clients reach the repository repo of
// the organization org.
func Address(
	org string,
	repo string,
) string {
	return RoutePrefix + org + "/" + repo + "/"
}

// BaseURL is the address the client reached, scheme and host, behind a TLS proxy too: the one the links
// Alvenia writes for that client must use.
func BaseURL(
	r *http.Request,
) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// Authorize is the decision Dispatch takes, for a format whose request turns out to write only once read,
// such as a Git LFS batch asking to upload.
func (s *Service) Authorize(
	r *http.Request,
	repo meta.Repository,
	write bool,
) error {
	return s.authz.Authorize(r, repo, write)
}

// ReadableRepository returns the repository name of the organization org, of format unless empty, when r may
// read it: a format reading another repository than the one a request names, as a registry mounting a blob
// from it, finds and authorizes it as Dispatch does.
func (s *Service) ReadableRepository(
	r *http.Request,
	org string,
	name string,
	format string,
) (meta.Repository, error) {
	repo, err := s.repositoryAt(r.Context(), org, name, format)
	if err != nil {
		return meta.Repository{}, err
	}
	if err := s.authz.Authorize(r, repo, false); err != nil {
		return meta.Repository{}, err
	}
	return repo, nil
}

// repositoryAt is the repository name of the organization org, ErrNotFound unless of format when one is given.
func (s *Service) repositoryAt(
	ctx context.Context,
	org string,
	name string,
	format string,
) (meta.Repository, error) {
	repo, err := s.db.RepositoryAt(ctx, org, name)
	if errors.Is(err, meta.ErrNotFound) || (err == nil && format != "" && repo.Format != format) {
		return meta.Repository{}, fmt.Errorf("repository %s/%s: %w", org, name, ErrNotFound)
	}
	return repo, err
}

// Router dispatches /repository/<organization>/<name>/... to the format of the named repository.
func (s *Service) Router() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, after, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, RoutePrefix), "/")
		name, rest, _ := strings.Cut(after, "/")
		// The rest as the client escaped it too, for a format reading a %2F inside a segment.
		_, escapedAfter, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), RoutePrefix), "/")
		_, escapedRest, _ := strings.Cut(escapedAfter, "/")
		s.dispatch(w, r, org, name, rest, escapedRest, "")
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
	s.dispatch(w, r, org, name, rest, "", format)
}

// dispatch is Dispatch with the rest also as the client escaped it, when known, which the format then reads in
// the request's escaped path.
func (s *Service) dispatch(
	w http.ResponseWriter,
	r *http.Request,
	org string,
	name string,
	rest string,
	escapedRest string,
	format string,
) {
	repo, err := s.repositoryAt(r.Context(), org, name, format)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "repository not found", http.StatusNotFound)
		return
	}
	if err != nil {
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
	// Kept only when it escapes the same path: EscapedPath ignores any other.
	if escapedRest != "" {
		r2.URL.RawPath = "/" + escapedRest
	} else {
		r2.URL.RawPath = ""
	}
	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	// Every body is bounded, a reading POST's too.
	if write {
		r2.Body = http.MaxBytesReader(w, r.Body, s.UploadLimit(repo))
	}
	if rd, ok := f.(Reader); ok && write && rd.Reads(r2) {
		write = false
	}
	if err := s.authz.Authorize(r, repo, write); err != nil {
		s.WriteError(w, r, err)
		return
	}
	f.Handler(repo, s).ServeHTTP(w, r2)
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
			c, err := s.Stream(r.Context(), repo, p)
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
	case TooLarge(err):
		http.Error(w, "upload larger than the repository allows", http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ErrReadOnly):
		http.Error(w, err.Error(), http.StatusMethodNotAllowed)
	case errors.Is(err, ErrRemote):
		s.logger.Warn("remote failed", "method", r.Method, "path", r.URL.Path, "error", err)
		http.Error(w, "remote repository failed", http.StatusBadGateway)
	case errors.Is(err, ErrBadPath):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, ErrExists), errors.Is(err, ErrConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, ErrMissingContent), errors.Is(err, ErrMalformed):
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

// BadBody answers a request body that could not be read as what: 413 when it outgrew the repository's limit,
// 400 otherwise.
func (s *Service) BadBody(
	w http.ResponseWriter,
	r *http.Request,
	what string,
	err error,
) {
	if TooLarge(err) {
		s.WriteError(w, r, err)
		return
	}
	http.Error(w, "invalid "+what+": "+err.Error(), http.StatusBadRequest)
}

// TooLarge reports whether err comes from an upload past the limit of its repository.
func TooLarge(
	err error,
) bool {
	var past *http.MaxBytesError
	return errors.Is(err, ErrTooLarge) || errors.As(err, &past)
}

// WriteJSON answers v as JSON, or nothing to a HEAD; a value that cannot be encoded is a 500, not a cut body.
func WriteJSON(
	w http.ResponseWriter,
	r *http.Request,
	v any,
) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode the answer", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(append(body, '\n'))
}

// ServePublicKey answers the armored public keys repo signs with, the current one first, then those being
// retired: a client importing them all verifies every signature of a transition.
func (s *Service) ServePublicKey(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
) {
	keys, err := s.SigningKeys(r.Context(), repo)
	if err != nil {
		s.WriteError(w, r, err)
		return
	}
	if len(keys) == 0 {
		http.Error(w, repo.Name+" signs with no key", http.StatusNotFound)
		return
	}
	var armored strings.Builder
	for _, k := range keys {
		public, err := k.Public()
		if err != nil {
			s.WriteError(w, r, err)
			return
		}
		armored.WriteString(public)
		armored.WriteString("\n")
	}
	w.Header().Set("Content-Type", "application/pgp-keys")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.WriteString(w, armored.String())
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
	if c.Streamed {
		s.serveStream(w, r, c)
		return
	}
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

// serveStream sends bytes a proxy receives as they come, with the type and size its remote announced and no
// ETag, the digest being known only at the end. A download that fails aborts the response, so that the client
// never takes what it received for the whole file, even without a size to check.
func (s *Service) serveStream(
	w http.ResponseWriter,
	r *http.Request,
	c Content,
) {
	contentType := c.Asset.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	if c.Asset.Size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(c.Asset.Size, 10))
	}
	if r.Method == http.MethodHead {
		return
	}
	// Each part is flushed as it comes, else the response buffer would hold it until the end of a slow remote.
	flusher := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := c.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = flusher.Flush()
		}
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			s.logger.Warn("streamed download aborted", "path", r.URL.Path, "error", err)
			panic(http.ErrAbortHandler)
		}
	}
}
