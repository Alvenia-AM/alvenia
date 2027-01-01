// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// UserAgent names the proxy to the remotes it fetches from.
const UserAgent = "Alvenia (+https://github.com/alvenia-am/alvenia)"

// remoteGet asks the remote for path, through the format when it is a Fetcher.
func (s *Service) remoteGet(
	ctx context.Context,
	repo meta.Repository,
	path string,
	url string,
) (*http.Response, error) {
	client, err := s.remoteClient(ctx, repo)
	if err != nil {
		return nil, err
	}
	if f, ok := s.formats[repo.Format].(Fetcher); ok {
		return f.Fetch(ctx, client, repo, path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// Maven Central, behind Cloudflare, answers 429 to the default Go user agent.
	req.Header.Set("User-Agent", UserAgent)
	return client.Do(req)
}

func (s *Service) proxied(
	ctx context.Context,
	repo meta.Repository,
	path string,
	stream bool,
) (Content, error) {
	cached, err := s.db.Asset(ctx, repo.ID, path)
	found := err == nil
	if err != nil && !errors.Is(err, meta.ErrNotFound) {
		return Content{}, err
	}
	if found && s.fresh(repo, cached) {
		return s.open(ctx, repo, cached)
	}
	var c Content
	if stream {
		c, err = s.stream(ctx, repo, path)
	} else {
		var fetched meta.Asset
		if fetched, err = s.fetch(ctx, repo, path); err == nil {
			c, err = s.open(ctx, repo, fetched)
		}
	}
	switch {
	case err == nil:
		return c, nil
	case errors.Is(err, ErrNotFound):
		return Content{}, err
	case found:
		s.logger.Warn("remote failed, serving the cached copy", "repository", repo.Name, "path", path, "error", err)
		return s.open(ctx, repo, cached)
	default:
		return Content{}, err
	}
}

// fresh reports whether a cached asset can be served without asking the remote.
func (s *Service) fresh(
	repo meta.Repository,
	asset meta.Asset,
) bool {
	f, ok := s.formats[repo.Format]
	if !ok || !f.Mutable(asset.Path) {
		return true
	}
	return s.now().Sub(asset.VerifiedAt) < repo.MetadataMaxAge
}

// fetch downloads path from the remote into the cache; concurrent calls for one path share one download. A
// path the remote lacked is not asked again for the proxy's not-found cache, nor a remote blocked after failures
// in a row before its retry.
func (s *Service) fetch(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (meta.Asset, error) {
	if s.remotes.lacks(repo, path, s.notFoundTTL(repo, path), s.now()) {
		return meta.Asset{}, fmt.Errorf("%s on remote of %s, remembered: %w", path, repo.Name, ErrNotFound)
	}
	key := fmt.Sprintf("%d/%s", repo.ID, path)
	v, err, _ := s.fetches.Do(key, func() (any, error) {
		// Detached from the first caller, so its disconnect does not fail the others waiting on the same fetch.
		ctx := context.WithoutCancel(ctx)
		outage, err := s.gate(ctx, repo)
		if err != nil {
			return nil, err
		}
		asset, err := s.download(ctx, repo, path)
		s.record(ctx, repo, outage, err)
		if errors.Is(err, ErrNotFound) {
			s.remotes.remember(repo, path, s.now())
		}
		return asset, err
	})
	if err != nil {
		return meta.Asset{}, err
	}
	return v.(meta.Asset), nil
}

func (s *Service) download(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (meta.Asset, error) {
	url := strings.TrimSuffix(repo.RemoteURL, "/") + "/" + path
	resp, err := s.remoteGet(ctx, repo, path, url)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRemote) {
		return meta.Asset{}, err
	}
	if err != nil {
		return meta.Asset{}, fmt.Errorf("%w: %w: fetch %s: %v", ErrRemote, errUnavailable, url, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return meta.Asset{}, fmt.Errorf("%s on remote of %s: %w", path, repo.Name, ErrNotFound)
	case resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests:
		return meta.Asset{}, fmt.Errorf("%w: %w: fetch %s: remote answered %s", ErrRemote, errUnavailable, url, resp.Status)
	case resp.StatusCode != http.StatusOK:
		return meta.Asset{}, fmt.Errorf("%w: fetch %s: remote answered %s", ErrRemote, url, resp.Status)
	}
	body := io.Reader(resp.Body)
	// A client waits to follow this download: the remote's answer goes to it as it is stored.
	if t := s.transfers.claim(fmt.Sprintf("%d/%s", repo.ID, path)); t != nil {
		if err := t.start(resp.Header.Get("Content-Type"), resp.ContentLength); err != nil {
			s.logger.Warn("download not streamed", "repository", repo.Name, "path", path, "error", err)
		} else {
			body = io.TeeReader(resp.Body, t)
		}
	}
	return s.save(ctx, repo, Upload{Path: path, ContentType: resp.Header.Get("Content-Type")}, body)
}

// Remote sends a request to the remote of repo, a proxy, or to a host its remote names, such as a storage
// service, with header: the proxy's credentials go to its remote's host only, a remote blocked after failures in
// a row is not asked before its retry, and an unreachable remote, or one answering 5xx or 429, counts toward
// blocking it. The caller closes the response, which is returned whatever its status.
func (s *Service) Remote(
	ctx context.Context,
	repo meta.Repository,
	method string,
	address string,
	header http.Header,
) (*http.Response, error) {
	if repo.Type != meta.Proxy {
		return nil, fmt.Errorf("the remote of %s repository %s: %w", repo.Type, repo.Name, ErrNotFound)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return nil, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	client, err := s.remoteClient(ctx, repo)
	if err != nil {
		return nil, err
	}
	outage, err := s.gate(ctx, repo)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	// A signed address keeps its signature, in its query, out of the errors, which the logs and the outage keep.
	where := *req.URL
	where.RawQuery = ""
	if err != nil && ctx.Err() != nil {
		// The caller gave up: that tells nothing of the remote, which neither fails nor recovers by it.
		return nil, fmt.Errorf("%w: %s %s: %w", ErrRemote, req.Method, where.Redacted(), ctx.Err())
	}
	var answer error
	switch {
	case err != nil:
		cause := err
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			cause = urlErr.Err
		}
		answer = fmt.Errorf("%w: %w: %s %s: %v", ErrRemote, errUnavailable, req.Method, where.Redacted(), cause)
	case resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests:
		answer = fmt.Errorf("%w: %w: %s %s: remote answered %s", ErrRemote, errUnavailable, req.Method, where.Redacted(), resp.Status)
	}
	s.record(ctx, repo, outage, answer)
	if err != nil {
		return nil, answer
	}
	return resp, nil
}

// Forward sends a request the remote of a proxy answers without anything to cache, such as an audit of
// dependencies, and returns its response for the caller to pass on and close.
func (s *Service) Forward(
	ctx context.Context,
	repo meta.Repository,
	method string,
	path string,
	header http.Header,
	body io.Reader,
) (*http.Response, error) {
	if repo.Type != meta.Proxy {
		return nil, fmt.Errorf("forward to %s repository %s: %w", repo.Type, repo.Name, ErrNotFound)
	}
	url := strings.TrimSuffix(repo.RemoteURL, "/") + "/" + path
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Accept", "Content-Type", "Content-Encoding"} {
		if v := header.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	req.Header.Set("User-Agent", UserAgent)
	client, err := s.remoteClient(ctx, repo)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %v", ErrRemote, method, url, err)
	}
	return resp, nil
}
