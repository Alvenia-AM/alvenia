// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// blockAfter is how many failures in a row of a remote, on one instance, block it for every instance.
	blockAfter = 3
	// firstRetry is the wait before a blocked remote is tried again, doubled at each failed retry up to lastRetry.
	firstRetry = 30 * time.Second
	lastRetry  = 15 * time.Minute
	// notFoundCapacity bounds the paths remembered missing; the memory is emptied when it is full.
	notFoundCapacity = 100_000
)

// errUnavailable marks a failure of the remote itself, unreachable or erring (5xx, 429), which counts toward
// blocking it; a refusal, a 404 or content the format rejects does not.
var errUnavailable = errors.New("remote unavailable")

// retryIn is the wait before a remote that failed failures times in a row is tried again.
func retryIn(
	failures int,
) time.Duration {
	wait := firstRetry
	for range failures - blockAfter {
		if wait *= 2; wait >= lastRetry {
			return lastRetry
		}
	}
	return wait
}

// remoteState is what an instance keeps of the remotes of its proxies: the paths they lack, and their failures
// in a row before they are blocked.
type remoteState struct {
	mu       sync.Mutex
	notFound map[string]time.Time
	failures map[int64]int
}

func newRemoteState() *remoteState {
	return &remoteState{notFound: map[string]time.Time{}, failures: map[int64]int{}}
}

func notFoundKey(
	repo meta.Repository,
	path string,
) string {
	return fmt.Sprintf("%d/%s", repo.ID, path)
}

// lacks reports whether the remote of repo answered that path does not exist less than ttl ago.
func (r *remoteState) lacks(
	repo meta.Repository,
	path string,
	ttl time.Duration,
	now time.Time,
) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.notFound[notFoundKey(repo, path)]
	return ok && now.Sub(at) < ttl
}

func (r *remoteState) remember(
	repo meta.Repository,
	path string,
	now time.Time,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.notFound) >= notFoundCapacity {
		clear(r.notFound)
	}
	r.notFound[notFoundKey(repo, path)] = now
}

// failed counts a failure of the remote of repo and returns how many in a row it reached; ok resets it.
func (r *remoteState) failed(
	repoID int64,
	ok bool,
) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok {
		delete(r.failures, repoID)
		return 0
	}
	r.failures[repoID]++
	return r.failures[repoID]
}

// notFoundTTL is how long a path missing from the remote of repo is remembered: its setting, or its index max
// age when shorter for an index, which must see a new version as soon as it would otherwise.
func (s *Service) notFoundTTL(
	repo meta.Repository,
	path string,
) time.Duration {
	if f, ok := s.formats[repo.Format]; ok && f.Mutable(path) {
		return min(repo.NotFoundCache, repo.MetadataMaxAge)
	}
	return repo.NotFoundCache
}

// gate lets a request ask the remote of repo: always while it is not blocked, and while it is, only the one
// request of one instance whose turn to retry it came; it returns the outage that lasts, if any.
func (s *Service) gate(
	ctx context.Context,
	repo meta.Repository,
) (*meta.Outage, error) {
	o, err := s.db.OpenOutage(ctx, repo.ID)
	if errors.Is(err, meta.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	claimed, err := s.db.ClaimRetry(ctx, o.ID, retryIn(o.Failures+1))
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, fmt.Errorf("%w: the remote of %s is blocked since %s after %d failures in a row, the last: %s",
			ErrRemote, repo.Name, o.StartedAt.UTC().Format(time.RFC3339), o.Failures, o.LastError)
	}
	return &o, nil
}

// record keeps what the remote of repo answered: a failure counts toward blocking it, or fails its retry; any
// other answer unblocks it. A failure to record is logged, the request answered regardless.
func (s *Service) record(
	ctx context.Context,
	repo meta.Repository,
	outage *meta.Outage,
	answer error,
) {
	failed := errors.Is(answer, errUnavailable)
	n := s.remotes.failed(repo.ID, !failed)
	var err error
	switch {
	case failed && outage != nil:
		err = s.db.FailRetry(ctx, outage.ID, answer.Error())
	case failed && n >= blockAfter:
		s.remotes.failed(repo.ID, true)
		if err = s.db.StartOutage(ctx, repo.ID, n, answer.Error(), retryIn(n)); err == nil {
			s.logger.Warn("remote blocked", "repository", repo.Name, "failures", n, "error", answer)
		}
	case !failed && outage != nil:
		if err = s.db.EndOutage(ctx, repo.ID); err == nil {
			s.logger.Info("remote unblocked", "repository", repo.Name)
		}
	}
	if err != nil {
		s.logger.Error("remote state not recorded", "repository", repo.Name, "error", err)
	}
}

// remoteClient is the client asking the remote of repo: the service's, which adds the proxy's credentials to
// the requests sent to the remote's host, and to no other.
func (s *Service) remoteClient(
	ctx context.Context,
	repo meta.Repository,
) (*http.Client, error) {
	if repo.RemoteAuth == "" {
		return s.client, nil
	}
	creds, err := s.db.RemoteCredentials(ctx, repo)
	if errors.Is(err, meta.ErrNotFound) {
		return s.client, nil
	}
	if err != nil {
		return nil, err
	}
	remote, err := url.Parse(repo.RemoteURL)
	if err != nil {
		return nil, fmt.Errorf("%w: remote %s: %v", ErrRemote, repo.RemoteURL, err)
	}
	base := s.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client := *s.client
	client.Transport = &credentialed{base: base, host: remote.Host, creds: creds}
	return &client, nil
}

// credentialed authenticates the requests to one host.
type credentialed struct {
	base  http.RoundTripper
	host  string
	creds meta.RemoteCredentials
}

func (t *credentialed) RoundTrip(
	req *http.Request,
) (*http.Response, error) {
	if strings.EqualFold(req.URL.Host, t.host) && req.Header.Get("Authorization") == "" {
		req = req.Clone(req.Context())
		if t.creds.Type == meta.RemoteBasic {
			req.SetBasicAuth(t.creds.Username, t.creds.Password)
		} else {
			req.Header.Set("Authorization", "Bearer "+t.creds.Token)
		}
	}
	return t.base.RoundTrip(req)
}

// AuthorizeTokenRequest adds to req the username and password of the proxy client asks for, as a registry's
// Bearer challenge names a token service on another host that issues tokens for them; it adds nothing for a
// proxy without them.
func AuthorizeTokenRequest(
	client *http.Client,
	req *http.Request,
) {
	if t, ok := client.Transport.(*credentialed); ok && t.creds.Type == meta.RemoteBasic {
		req.SetBasicAuth(t.creds.Username, t.creds.Password)
	}
}
