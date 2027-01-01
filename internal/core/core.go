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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
	"github.com/alvenia-am/alvenia/internal/snapshot"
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
	// ErrExists means an upload that must be new went to a path already holding an asset.
	ErrExists = errors.New("already exists")
	// ErrConflict means a change was prepared on a state that changed since, such as a branch that moved.
	ErrConflict = errors.New("conflict")
)

// Authorizer decides whether a request may read, or write when write is set, a repository.
// It returns nil, ErrUnauthenticated or ErrForbidden.
type Authorizer interface {
	Authorize(r *http.Request, repo meta.Repository, write bool) error
}

// URLSigner is implemented by an Authorizer that signs a path for a short read without credentials.
type URLSigner interface {
	SignPath(path string) url.Values
}

// UploadSigner is implemented by an Authorizer that signs a path for a short upload without credentials, until
// the moment it returns.
type UploadSigner interface {
	SignUpload(path string) (url.Values, time.Time)
}

// Identifier is implemented by an Authorizer that names the caller of a request, as a client asking who it is.
type Identifier interface {
	CallerName(r *http.Request) (string, error)
}

// ReadableLister is implemented by an Authorizer that lists the repositories the user behind a request may read,
// whatever repository a scoped token of theirs is limited to.
type ReadableLister interface {
	ReadableBy(r *http.Request) ([]int64, error)
}

// ScopedIssuer is implemented by an Authorizer that issues, to the caller of a request, a short-lived token of one
// repository, which a client hands a storage service of this instance.
type ScopedIssuer interface {
	ScopedToken(r *http.Request, repo meta.Repository, write bool) (string, time.Time, error)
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

// Reader is implemented by a format with requests that read through a method other than GET, such as the Git
// LFS batch POST: Dispatch then asks for read permission only, and the format asks Authorize for write once it
// knows the request writes.
type Reader interface {
	Reads(r *http.Request) bool
}

// Signer is implemented by a format whose hosted and group repositories sign their indexes, each with an
// OpenPGP key of its own (APT, Yum, Terraform); a proxy passes its remote's signatures on.
type Signer interface {
	SignsIndexes()
}

// KeyLimited is implemented by a Signer whose clients verify keys of some algorithms only (Alpine: RSA); a
// generated key takes the first.
type KeyLimited interface {
	SigningAlgorithms() []signing.Algorithm
}

// Ungrouped is implemented by a format that offers no group (APT, Yum): a group would recompute and sign the
// whole of its members' indexes, a distribution's hundreds of MB, at every change of one.
type Ungrouped interface {
	Ungrouped()
}

// Fronted is implemented by a format whose clients require routes outside RoutePrefix.
type Fronted interface {
	// Front returns its handlers by the pattern of the routes they serve.
	Front(svc *Service) map[string]http.Handler
}

// Content is an asset and its open bytes; the caller closes Body.
type Content struct {
	Asset meta.Asset
	Body  io.ReadCloser
	// Streamed is true for bytes a proxy receives from its remote as they come: the asset holds only its path,
	// type and size, -1 when unknown, and Body fails when the download does.
	Streamed bool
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
	remotes *remoteState
	// transfers are the downloads clients follow as they come.
	transfers *transfers
	// snapshots keeps the indexes formats compute from the database, for every format of this service.
	snapshots *snapshot.Cache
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
		db:        db,
		authz:     authz,
		client:    client,
		logger:    logger,
		formats:   byName,
		now:       time.Now,
		stores:    map[int64]blob.Store{},
		remotes:   newRemoteState(),
		transfers: &transfers{byID: map[string]*transfer{}},
		snapshots: snapshot.New(),
	}
}

// Snapshot returns the set of files a format computes for the index named name of repo, a hosted repository
// whose entries make its state, computing it with compute once per state of the entries under prefix; name
// stands for its prefix, as each format derives one from the other. compute serves every caller waiting for
// the same state: it is given a context no caller's cancellation ends.
func (s *Service) Snapshot(
	ctx context.Context,
	repo meta.Repository,
	name string,
	prefix string,
	compute func(context.Context) (snapshot.Set, error),
) (snapshot.Set, error) {
	// A group's state would not follow its members': its index is not one of its entries.
	if repo.Type != meta.Hosted {
		return nil, fmt.Errorf("the index %s of %s, a %s repository: %w", name, repo.Name, repo.Type, ErrReadOnly)
	}
	state, err := s.IndexedState(ctx, repo, prefix)
	if err != nil {
		return nil, err
	}
	return s.snapshots.Get(ctx, snapshotKey(repo, name), state, func() (snapshot.Set, bool, error) {
		detached := context.WithoutCancel(ctx)
		set, err := compute(detached)
		if err != nil {
			return nil, false, err
		}
		// Entries that changed while it was computed make a set of a later state: served, not kept as this one.
		after, err := s.IndexedState(detached, repo, prefix)
		if err != nil {
			s.logger.Warn("read the state of an index again", "repository", repo.Name, "index", name, "error", err)
		}
		return set, err == nil && after == state, nil
	})
}

// SnapshotFile returns a file of the states of repo's index name that this instance still keeps, by its SHA-256
// in hex.
func (s *Service) SnapshotFile(
	repo meta.Repository,
	name string,
	digest string,
) ([]byte, bool) {
	for _, files := range s.snapshots.Files(snapshotKey(repo, name)) {
		if data, ok := files[digest]; ok {
			return data, true
		}
	}
	return nil, false
}

// SnapshotNamed returns the file named file of the states of repo's index name that this instance still keeps.
func (s *Service) SnapshotNamed(
	repo meta.Repository,
	name string,
	file string,
) ([]byte, bool) {
	return s.snapshots.Named(snapshotKey(repo, name), file)
}

// snapshotKey names repo's index name, its format first.
func snapshotKey(
	repo meta.Repository,
	name string,
) string {
	return repo.Format + "/" + strconv.FormatInt(repo.ID, 10) + "/" + name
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

func (s *Service) Logger() *slog.Logger {
	return s.logger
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

// Held returns which of paths one of repos itself holds, in one query, without asking a remote.
func (s *Service) Held(
	ctx context.Context,
	repos []meta.Repository,
	paths []string,
) (map[string]bool, error) {
	ids := make([]int64, len(repos))
	for i, r := range repos {
		ids[i] = r.ID
	}
	return s.db.HeldPaths(ctx, ids, paths)
}

// IndexedUnder returns the assets repo itself holds under prefix with attributes: the entries of its index.
func (s *Service) IndexedUnder(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
) ([]meta.Asset, error) {
	return s.db.IndexedAssetsUnder(ctx, repo.ID, prefix)
}

// IndexedDirectlyUnder returns the entries of repo's index right under prefix, none of its sub-folders.
func (s *Service) IndexedDirectlyUnder(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
) ([]meta.Asset, error) {
	return s.db.IndexedAssetsDirectlyUnder(ctx, repo.ID, prefix)
}

// IndexedState names the state of repo's index under prefix, which changes with every entry added or deleted.
func (s *Service) IndexedState(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
) (string, error) {
	return s.db.IndexedState(ctx, repo.ID, prefix)
}

// IndexedWith returns the entries of repo's index under prefix whose attribute key is value.
func (s *Service) IndexedWith(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
	key string,
	value string,
) ([]meta.Asset, error) {
	return s.db.IndexedAssetsWith(ctx, repo.ID, prefix, key, value)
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

// SignedURL is the address of path in repo that reads it without credentials for a few minutes, as an archive a
// registry hands a client that sends none with its download; without a URLSigner it is the plain address.
func (s *Service) SignedURL(
	r *http.Request,
	repo meta.Repository,
	path string,
) string {
	address := Address(repo.Organization, repo.Name) + path
	signer, ok := s.authz.(URLSigner)
	if !ok {
		return BaseURL(r) + address
	}
	return BaseURL(r) + address + "?" + signer.SignPath(address).Encode()
}

// SignedUploadURL is the address of path in repo that takes a PUT without credentials for a few minutes, as the
// upload address a Git LFS batch hands a client that sends none, and when it stops; without an UploadSigner it is
// the plain address, with no end.
func (s *Service) SignedUploadURL(
	r *http.Request,
	repo meta.Repository,
	path string,
) (string, time.Time) {
	address := Address(repo.Organization, repo.Name) + path
	signer, ok := s.authz.(UploadSigner)
	if !ok {
		return BaseURL(r) + address, time.Time{}
	}
	query, expires := signer.SignUpload(address)
	return BaseURL(r) + address + "?" + query.Encode(), expires
}

// CallerName is the name of the user r authenticates, or ErrUnauthenticated for an anonymous one.
func (s *Service) CallerName(
	r *http.Request,
) (string, error) {
	id, ok := s.authz.(Identifier)
	if !ok {
		return "", ErrUnauthenticated
	}
	return id.CallerName(r)
}

// ReadableBy lists the repositories the user behind r may read, whatever repository a scoped token of theirs is
// limited to; without a ReadableLister, none.
func (s *Service) ReadableBy(
	r *http.Request,
) ([]int64, error) {
	lister, ok := s.authz.(ReadableLister)
	if !ok {
		return nil, nil
	}
	return lister.ReadableBy(r)
}

// ScopedToken returns a token that reaches repo alone, for writes when write is set, for the caller of r, and when
// it expires: the caller must have that access now.
func (s *Service) ScopedToken(
	r *http.Request,
	repo meta.Repository,
	write bool,
) (string, time.Time, error) {
	issuer, ok := s.authz.(ScopedIssuer)
	if !ok {
		return "", time.Time{}, fmt.Errorf("scoped tokens of %s: %w", repo.Name, ErrNotFound)
	}
	return issuer.ScopedToken(r, repo, write)
}

// Groups reports whether the format named format offers groups: all do but an Ungrouped one this instance
// serves, so a format it does not know counts as grouped.
func (s *Service) Groups(
	format string,
) bool {
	_, ungrouped := s.formats[format].(Ungrouped)
	return !ungrouped
}

// Signs reports whether repo signs its indexes: a hosted or group repository of a Signer format.
func (s *Service) Signs(
	repo meta.Repository,
) bool {
	_, ok := s.formats[repo.Format].(Signer)
	return ok && repo.Type != meta.Proxy
}

// SigningAlgorithms are the algorithms of the keys the clients of format verify, the default first.
func (s *Service) SigningAlgorithms(
	format string,
) []signing.Algorithm {
	if limited, ok := s.formats[format].(KeyLimited); ok {
		return limited.SigningAlgorithms()
	}
	return signing.Algorithms()
}

// SigningKeys returns the keys repo signs with, the current one first, then those being retired.
func (s *Service) SigningKeys(
	ctx context.Context,
	repo meta.Repository,
) ([]*signing.Key, error) {
	stored, err := s.db.SigningKeys(ctx, repo)
	if err != nil {
		return nil, err
	}
	keys := make([]*signing.Key, len(stored))
	for i, k := range stored {
		if keys[i], err = signing.Parse(k.Private); err != nil {
			return nil, fmt.Errorf("signing key %s of %s: %w", k.Fingerprint, repo.Name, err)
		}
	}
	return keys, nil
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
	return s.get(ctx, repo, path, map[int64]bool{}, false)
}

// Stream resolves path in repo as Get does, for bytes that go to a client as they are: a proxy missing them
// sends them as its remote does, without waiting for the end of the download.
func (s *Service) Stream(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (Content, error) {
	return s.get(ctx, repo, path, map[int64]bool{}, true)
}

func (s *Service) get(
	ctx context.Context,
	repo meta.Repository,
	path string,
	visited map[int64]bool,
	stream bool,
) (Content, error) {
	switch repo.Type {
	case meta.Hosted:
		return s.local(ctx, repo, path)
	case meta.Proxy:
		return s.proxied(ctx, repo, path, stream)
	case meta.Group:
		return s.grouped(ctx, repo, path, visited, stream)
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
	body, err := s.OpenContent(ctx, repo, asset.Digest)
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
	stream bool,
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
		c, err := s.get(ctx, m, path, visited, stream)
		if err == nil {
			return c, nil
		}
		if !errors.Is(err, ErrNotFound) {
			s.warnMember(repo, m, err, "path", path)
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

// AssetAt returns the asset repo itself holds at path, without opening its content, or ErrNotFound.
func (s *Service) AssetAt(
	ctx context.Context,
	repo meta.Repository,
	path string,
) (meta.Asset, error) {
	a, err := s.db.Asset(ctx, repo.ID, path)
	if errors.Is(err, meta.ErrNotFound) {
		return meta.Asset{}, fmt.Errorf("%s in %s: %w", path, repo.Name, ErrNotFound)
	}
	return a, err
}

// Upload is an asset a format stores in a hosted repository.
type Upload struct {
	Path        string
	ContentType string
	// Component is nil for an asset outside any component, such as a raw file.
	Component *meta.ComponentKey
	// Attributes is the JSON the format's index says of the asset, which AssetsUnder returns with it.
	Attributes json.RawMessage
	// New refuses, with ErrExists, a path that already holds an asset: a released version never changes.
	New bool
	// Digest, when set, is the SHA-256 the content must have, else ErrDigestMismatch.
	Digest blob.Digest
}

// Store records r as the asset u describes in a hosted repository. The content is read once, as it is stored;
// content of another digest than u.Digest is not stored, and a refusal after it is stored leaves its blob
// recorded, which the worker reclaims.
func (s *Service) Store(
	ctx context.Context,
	repo meta.Repository,
	u Upload,
	r io.Reader,
) (meta.Asset, error) {
	if repo.Type != meta.Hosted {
		return meta.Asset{}, fmt.Errorf("write to %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return s.save(ctx, repo, u, r)
}

// Leaves returns the hosted and proxy repositories repo stands for: repo itself, or the members of a group
// in order, nested groups flattened and each repository once. A format merging an index reads each of them.
func (s *Service) Leaves(
	ctx context.Context,
	repo meta.Repository,
) ([]meta.Repository, error) {
	if repo.Type != meta.Group {
		return []meta.Repository{repo}, nil
	}
	tree, err := s.db.GroupTree(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	var leaves []meta.Repository
	seen := map[int64]bool{}
	var walk func(meta.Repository)
	walk = func(r meta.Repository) {
		if seen[r.ID] {
			return
		}
		seen[r.ID] = true
		if r.Type != meta.Group {
			leaves = append(leaves, r)
			return
		}
		for _, m := range tree[r.ID] {
			walk(m)
		}
	}
	walk(repo)
	return leaves, nil
}

// EachLeaf calls read on each repository Leaves returns, in order, as a format merges their indexes. Like a
// group serving a file, it fails only when no repository answered: a missing index (ErrNotFound) is no
// answer and no failure, and another error is returned only when every repository failed or held nothing.
func (s *Service) EachLeaf(
	ctx context.Context,
	repo meta.Repository,
	read func(meta.Repository) error,
) error {
	leaves, err := s.Leaves(ctx, repo)
	if err != nil {
		return err
	}
	return s.EachOf(repo, leaves, read)
}

// FirstLeaf reads the members of repo in order until one answers, as a download needs one: a member's
// ErrNotFound goes on to the next, and only when none answered is a member's other failure returned.
func (s *Service) FirstLeaf(
	ctx context.Context,
	repo meta.Repository,
	read func(meta.Repository) error,
) error {
	leaves, err := s.Leaves(ctx, repo)
	if err != nil {
		return err
	}
	failure := fmt.Errorf("%s: %w", repo.Name, ErrNotFound)
	for _, leaf := range leaves {
		readErr := read(leaf)
		if readErr == nil {
			return nil
		}
		if !errors.Is(readErr, ErrNotFound) {
			s.warnMember(repo, leaf, readErr)
			failure = readErr
		}
	}
	return failure
}

// warnMember reports a member of the group repo that failed to answer, the others answering in its place, with
// what more says of the request.
func (s *Service) warnMember(
	repo meta.Repository,
	leaf meta.Repository,
	err error,
	more ...any,
) {
	s.logger.Warn("group member failed", append([]any{"group", repo.Name, "member", leaf.Name, "error", err}, more...)...)
}

// EachOf reads leaves, the members Leaves gave for repo, as EachLeaf does, so a caller reading them for many
// paths fetches them once.
func (s *Service) EachOf(
	repo meta.Repository,
	leaves []meta.Repository,
	read func(meta.Repository) error,
) error {
	var failure error
	answered := false
	for _, leaf := range leaves {
		readErr := read(leaf)
		switch {
		case readErr == nil:
			answered = true
		case errors.Is(readErr, ErrNotFound):
		default:
			s.warnMember(repo, leaf, readErr)
			failure = readErr
		}
	}
	if !answered && failure != nil {
		return failure
	}
	return nil
}

func (s *Service) save(
	ctx context.Context,
	repo meta.Repository,
	u Upload,
	r io.Reader,
) (meta.Asset, error) {
	// Refused before its content is read, so a republished version writes no blob; the insert refuses again
	// what races past this check.
	if u.New {
		held, err := s.Exists(ctx, repo, u.Path)
		if err != nil {
			return meta.Asset{}, err
		}
		if held {
			return meta.Asset{}, fmt.Errorf("%s in %s: %w", u.Path, repo.Name, ErrExists)
		}
	}
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return meta.Asset{}, err
	}
	// Reserved before its content is stored, for the orphan purge to leave the blob alone meanwhile.
	info, err := st.Put(ctx, r, func(info blob.Info) error {
		if u.Digest != "" && info.Digest != u.Digest {
			return ErrDigestMismatch
		}
		return s.db.ReserveBlob(ctx, repo.BlobStoreID, info)
	})
	if err != nil {
		return meta.Asset{}, fmt.Errorf("store %s in %s: %w", u.Path, repo.Name, err)
	}
	if u.ContentType == "" {
		u.ContentType = "application/octet-stream"
	}
	a, err := s.db.SaveAsset(ctx, meta.AssetInput{
		Repository:  repo,
		Path:        u.Path,
		Blob:        info,
		ContentType: u.ContentType,
		Component:   u.Component,
		Attributes:  u.Attributes,
		New:         u.New,
	})
	if u.New && errors.Is(err, meta.ErrConflict) {
		return meta.Asset{}, fmt.Errorf("%s in %s: %w", u.Path, repo.Name, ErrExists)
	}
	return a, err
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

// DeleteWithDigest deletes the entries of repo under prefix whose content is digest, ErrNotFound when none is.
func (s *Service) DeleteWithDigest(
	ctx context.Context,
	repo meta.Repository,
	prefix string,
	digest blob.Digest,
) error {
	if repo.Type == meta.Group {
		return fmt.Errorf("delete from group %s: %w", repo.Name, ErrReadOnly)
	}
	deleted, err := s.db.DeleteAssetsWithDigest(ctx, repo.ID, prefix, digest)
	if err == nil && deleted == 0 {
		return fmt.Errorf("%s under %s in %s: %w", digest, prefix, repo.Name, ErrNotFound)
	}
	return err
}

// Exclusive runs fn while no other call of any instance runs for the same name in repo, such as a read, change
// and write of the metadata a format keeps for one package.
func (s *Service) Exclusive(
	ctx context.Context,
	repo meta.Repository,
	name string,
	fn func() error,
) error {
	return s.db.Exclusive(ctx, strconv.FormatInt(repo.ID, 10)+"/"+name, fn)
}
