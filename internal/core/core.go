// SPDX-License-Identifier: EUPL-1.2

// Package core resolves requests against hosted, proxy and group repositories,
// whatever their format.
//
// A hosted repository serves what was published to it. A proxy serves its cache
// and fills it from its remote: an immutable asset (a released artifact) is
// fetched once and kept, while a mutable one (an index, a metadata file, as the
// format decides) is fetched again once older than the repository's metadata
// max age. When the remote fails, a proxy serves its stale copy rather than an
// error; a remote 404 is passed on. Concurrent requests for the same missing
// asset share one remote fetch. A group tries its members in order and serves
// the first match; it reports a member failure only when no member matched.
//
// Formats add their protocol on top: they read and write assets through the
// Service and never touch blob stores or the database themselves.
package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

var (
	// ErrNotFound means no asset matches the path.
	ErrNotFound = errors.New("not found")
	// ErrReadOnly means the repository type does not accept the write.
	ErrReadOnly = errors.New("repository is read-only")
	// ErrRemote means a proxy's remote failed and no cached copy could stand in.
	ErrRemote = errors.New("remote repository failed")
	// ErrBadPath means the path is not a clean relative path.
	ErrBadPath = errors.New("invalid path")
	// ErrUnauthenticated means the request needs valid credentials.
	ErrUnauthenticated = errors.New("authentication required")
	// ErrForbidden means the authenticated user lacks the permission.
	ErrForbidden = errors.New("forbidden")
	// ErrTooLarge means an upload outgrew the limit of its repository.
	ErrTooLarge = errors.New("upload too large")
	// ErrDigestMismatch means uploaded content is not the one its client announced.
	ErrDigestMismatch = errors.New("content does not match its digest")
)

// Authorizer decides whether a request may read, or write when write is set, a repository.
// It returns nil, ErrUnauthenticated or ErrForbidden.
type Authorizer interface {
	Authorize(r *http.Request, repo meta.Repository, write bool) error
}

// Format is the protocol of one package ecosystem.
type Format interface {
	Name() string
	// Mutable reports whether the asset at path can change upstream, so a proxy revalidates it.
	Mutable(path string) bool
	// Handler serves the format's protocol for repo; request paths are relative to the repository.
	Handler(repo meta.Repository, svc *Service) http.Handler
}

// UploadSizer is implemented by a format whose uploads usually differ from DefaultMaxUpload, such as Docker
// layers or PyPI packages; it gives the limit of a repository that sets none.
type UploadSizer interface {
	MaxUpload() int64
}

// DefaultMaxUpload bounds an upload to a repository that sets no limit, in a format that gives none.
const DefaultMaxUpload int64 = 1 << 30

// Fetcher is implemented by a format whose remotes need more than a GET of <remote URL>/<path>,
// such as authentication or content negotiation; it returns the remote's response as is.
type Fetcher interface {
	Fetch(ctx context.Context, client *http.Client, repo meta.Repository, path string) (*http.Response, error)
}

// Fronted is implemented by a format whose clients require routes outside RoutePrefix.
type Fronted interface {
	Front(svc *Service) (prefix string, h http.Handler)
}

// Content is an asset and its open bytes; the caller closes Body.
type Content struct {
	Asset meta.Asset
	Body  io.ReadCloser
}

// Service is the format-independent access to repositories.
type Service struct {
	db      *meta.DB
	authz   Authorizer
	client  *http.Client
	logger  *slog.Logger
	formats map[string]Format
	now     func() time.Time
	// UploadCeiling caps the limit of every repository; zero leaves them as they are.
	UploadCeiling int64

	mu      sync.Mutex
	stores  map[int64]blob.Store
	fetches singleflight.Group
}

// NewService serves the given formats behind authz; client fetches from proxy remotes.
func NewService(
	db *meta.DB,
	authz Authorizer,
	client *http.Client,
	logger *slog.Logger,
	formats ...Format,
) *Service {
	byName := make(map[string]Format, len(formats))
	for _, f := range formats {
		byName[f.Name()] = f
	}
	return &Service{
		db:      db,
		authz:   authz,
		client:  client,
		logger:  logger,
		formats: byName,
		now:     time.Now,
		stores:  map[int64]blob.Store{},
	}
}

// UploadLimit is the size an upload to repo may reach: its own limit, else its format's default, capped by the
// instance's ceiling.
func (s *Service) UploadLimit(
	repo meta.Repository,
) int64 {
	limit := repo.MaxUploadBytes
	if limit == 0 {
		limit = DefaultMaxUpload
		if sizer, ok := s.formats[repo.Format].(UploadSizer); ok {
			limit = sizer.MaxUpload()
		}
	}
	if s.UploadCeiling > 0 {
		limit = min(limit, s.UploadCeiling)
	}
	return limit
}

// Formats returns the served formats.
func (s *Service) Formats() []Format {
	out := make([]Format, 0, len(s.formats))
	for _, f := range s.formats {
		out = append(out, f)
	}
	return out
}

// List returns what repo itself holds directly under prefix.
func (s *Service) List(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
) ([]meta.Entry, error) {
	return s.db.Children(ctx, repo.ID, prefix)
}

// AssetsUnder returns the assets repo itself holds under prefix, at any depth.
func (s *Service) AssetsUnder(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
) ([]meta.Asset, error) {
	return s.db.AssetsUnder(ctx, repo.ID, prefix)
}

// HasFormat reports whether the service serves the named format.
func (s *Service) HasFormat(
	name string,
) bool {
	_, ok := s.formats[name]
	return ok
}

// CleanPath validates a repository-relative path: no leading slash, no empty, "." or ".." segment.
func CleanPath(
	p string,
) (string, error) {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("%w: %q", ErrBadPath, p)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: %q", ErrBadPath, p)
		}
	}
	return p, nil
}

func (s *Service) store(
	ctx context.Context,
	id int64,
) (blob.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.stores[id]; ok {
		return st, nil
	}
	rec, err := s.db.BlobStore(ctx, id)
	if err != nil {
		return nil, err
	}
	st, err := blob.Open(rec.Type, rec.Config)
	if err != nil {
		return nil, fmt.Errorf("open blob store %s: %w", rec.Name, err)
	}
	s.stores[id] = st
	return st, nil
}

// Get resolves path in repo according to its type.
func (s *Service) Get(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (Content, error) {
	return s.get(ctx, repo, path, map[int64]bool{})
}

func (s *Service) get(
	ctx context.Context,
	repo meta.Repository,
	path string,
	visited map[int64]bool,
) (Content, error) {
	switch repo.Type {
	case meta.Hosted:
		return s.local(ctx, repo, path)
	case meta.Proxy:
		return s.proxied(ctx, repo, path)
	case meta.Group:
		return s.grouped(ctx, repo, path, visited)
	default:
		return Content{}, fmt.Errorf("repository %s has unknown type %q", repo.Name, repo.Type)
	}
}

func (s *Service) local(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (Content, error) {
	asset, err := s.db.Asset(ctx, repo.ID, path)
	if errors.Is(err, meta.ErrNotFound) {
		return Content{}, fmt.Errorf("%s in %s: %w", path, repo.Name, ErrNotFound)
	}
	if err != nil {
		return Content{}, err
	}
	return s.open(ctx, repo, asset)
}

func (s *Service) open(
	ctx context.Context,
	repo meta.Repository,
	asset meta.Asset,
) (Content, error) {
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return Content{}, err
	}
	body, err := st.Open(ctx, asset.Digest)
	if err != nil {
		return Content{}, fmt.Errorf("%s in %s: %w", asset.Path, repo.Name, err)
	}
	// A download that cannot be recorded is still served; the cleanup policy only sees it as older.
	if err := s.db.TouchDownload(ctx, asset.ID); err != nil {
		s.logger.Warn("download not recorded", "repository", repo.Name, "path", asset.Path, "error", err)
	}
	return Content{Asset: asset, Body: body}, nil
}

func (s *Service) grouped(
	ctx context.Context,
	repo meta.Repository,
	path string,
	visited map[int64]bool,
) (Content, error) {
	if visited[repo.ID] {
		return Content{}, fmt.Errorf("group %s contains itself: %w", repo.Name, ErrNotFound)
	}
	visited[repo.ID] = true
	members, err := s.db.GroupMembers(ctx, repo.ID)
	if err != nil {
		return Content{}, err
	}
	var failure error
	for _, m := range members {
		c, err := s.get(ctx, m, path, visited)
		if err == nil {
			return c, nil
		}
		if !errors.Is(err, ErrNotFound) {
			s.logger.Warn("group member failed", "group", repo.Name, "member", m.Name, "path", path, "error", err)
			failure = err
		}
	}
	if failure != nil {
		return Content{}, failure
	}
	return Content{}, fmt.Errorf("%s in %s: %w", path, repo.Name, ErrNotFound)
}

// Exists reports whether repo itself holds an asset at path, without asking a remote or a member.
func (s *Service) Exists(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (bool, error) {
	_, err := s.db.Asset(ctx, repo.ID, path)
	if errors.Is(err, meta.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Put stores r as the asset at path of a hosted repository.
func (s *Service) Put(
	ctx context.Context,
	repo meta.Repository,
	path string,
	contentType string,
	component *meta.ComponentKey,
	r io.Reader,
) (meta.Asset, error) {
	return s.PutDigest(ctx, repo, path, contentType, component, r, "")
}

// PutDigest stores r like Put, and records it only when its SHA-256 is want, unless want is empty: the content
// is read once, as it is stored. A mismatch returns ErrDigestMismatch and leaves an unrecorded blob, which the
// worker reclaims.
func (s *Service) PutDigest(
	ctx context.Context,
	repo meta.Repository,
	path string,
	contentType string,
	component *meta.ComponentKey,
	r io.Reader,
	want blob.Digest,
) (meta.Asset, error) {
	if repo.Type != meta.Hosted {
		return meta.Asset{}, fmt.Errorf("write to %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return s.save(ctx, repo, path, contentType, component, r, want)
}

func (s *Service) save(
	ctx context.Context,
	repo meta.Repository,
	path string,
	contentType string,
	component *meta.ComponentKey,
	r io.Reader,
	want blob.Digest,
) (meta.Asset, error) {
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return meta.Asset{}, err
	}
	info, err := st.Put(ctx, r)
	if err != nil {
		return meta.Asset{}, fmt.Errorf("store %s in %s: %w", path, repo.Name, err)
	}
	if want != "" && info.Digest != want {
		return meta.Asset{}, fmt.Errorf("%s in %s: %w", path, repo.Name, ErrDigestMismatch)
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return s.db.SaveAsset(ctx, meta.AssetInput{
		Repository:  repo,
		Path:        path,
		Blob:        info,
		ContentType: contentType,
		Component:   component,
	})
}

// Delete removes the asset at path from a hosted repository or from a proxy's cache.
func (s *Service) Delete(
	ctx context.Context,
	repo meta.Repository,
	path string,
) error {
	if repo.Type == meta.Group {
		return fmt.Errorf("delete from group %s: %w", repo.Name, ErrReadOnly)
	}
	err := s.db.DeleteAsset(ctx, repo.ID, path)
	if errors.Is(err, meta.ErrNotFound) {
		return fmt.Errorf("%s in %s: %w", path, repo.Name, ErrNotFound)
	}
	return err
}
