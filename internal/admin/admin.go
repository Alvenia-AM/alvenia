// SPDX-License-Identifier: EUPL-1.2

// Package admin holds the administration rules shared by the REST API and the web interface:
// what a valid repository, group, user or permission is, and how it is created.
package admin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// ErrInvalid marks a request the caller must correct.
var ErrInvalid = errors.New("invalid request")

// Invalid builds an ErrInvalid with its reason, the message id and its values as name, value pairs.
func Invalid(
	id string,
	pairs ...any,
) error {
	return i18n.NewError(ErrInvalid, id, pairs...)
}

// NamePattern is what repository, user, blob store and token names must match, to stay safe in a URL path segment.
const NamePattern = `^[a-z0-9][a-z0-9._-]{0,63}$`

var nameRe = regexp.MustCompile(NamePattern)

// ValidName reports whether name matches NamePattern.
func ValidName(
	name string,
) bool {
	return nameRe.MatchString(name)
}

// MinPassword is the shortest password a user may be given, in characters.
const MinPassword = 12

// checkPassword counts characters, not bytes, as the contract's minLength does.
func checkPassword(
	password string,
) error {
	if utf8.RuneCountInString(password) < MinPassword {
		return Invalid("refusal.password.too-short", "Min", MinPassword)
	}
	return nil
}

// DefaultMetadataMaxAge is how long a proxy trusts a cached index when the request sets none.
const DefaultMetadataMaxAge = 24 * time.Hour

// DefaultNotFoundCache is how long a proxy remembers a path its remote lacks when the request sets nothing.
const DefaultNotFoundCache = time.Hour

// MaxMetadataMaxAge bounds how long a proxy trusts a cached index, and remembers a missing path.
const MaxMetadataMaxAge = 365 * 24 * time.Hour

// MaxCleanupUnusedDays bounds cleanup_unused_days, an SQL integer, to a century.
const MaxCleanupUnusedDays = 36500

// MetadataMaxAge converts n units to how long a proxy trusts a cached index, refused beyond MaxMetadataMaxAge
// before the product can overflow.
func MetadataMaxAge(
	n int,
	unit time.Duration,
) (time.Duration, error) {
	if n < 0 || n > int(MaxMetadataMaxAge/unit) {
		return 0, errMetadataMaxAge()
	}
	return time.Duration(n) * unit, nil
}

// checkMetadataMaxAge holds age to the range a proxy may trust its index for.
func checkMetadataMaxAge(
	age time.Duration,
) error {
	if age < 0 || age > MaxMetadataMaxAge {
		return errMetadataMaxAge()
	}
	return nil
}

// NotFoundCache converts n units to how long a proxy remembers a missing path, refused beyond a year.
func NotFoundCache(
	n int,
	unit time.Duration,
) (time.Duration, error) {
	if n < 0 || n > int(MaxMetadataMaxAge/unit) {
		return 0, errNotFoundCache()
	}
	return time.Duration(n) * unit, nil
}

func errNotFoundCache() error {
	return Invalid("refusal.proxy.not-found-cache-range", "Hours", int(MaxMetadataMaxAge/time.Hour), "Seconds", int(MaxMetadataMaxAge/time.Second))
}

func errMetadataMaxAge() error {
	return Invalid("refusal.proxy.index-max-age-range", "Hours", int(MaxMetadataMaxAge/time.Hour), "Seconds", int(MaxMetadataMaxAge/time.Second))
}

// Admin applies the administration rules.
type Admin struct {
	db      *meta.DB
	auth    *auth.Service
	svc     *core.Service
	storage Storage
}

// Storage is where the blob stores of the organizations may keep files on the server.
type Storage struct {
	// Root holds every directory written for a blob store, in one folder per organization; nothing is written
	// when it is not an absolute path.
	Root string
	// FileStores allows blob stores of type file, for an installation on its own servers; an S3 store may spool
	// under Root either way.
	FileStores bool
	// MaxUpload is the most a repository's upload limit may be set to; zero sets no ceiling.
	MaxUpload int64
}

// New builds the rules over the metadata, the users and the served formats, with what storage allows.
func New(
	db *meta.DB,
	authn *auth.Service,
	svc *core.Service,
	storage Storage,
) *Admin {
	storage.Root = filepath.Clean(storage.Root)
	return &Admin{db: db, auth: authn, svc: svc, storage: storage}
}

// RepositorySpec describes a repository to create, by names rather than ids.
type RepositorySpec struct {
	// OrganizationID is the organization the repository belongs to.
	OrganizationID int64
	Name           string
	Format         string
	Type           string
	// BlobStore names a blob store granted to the organization or to one above it.
	BlobStore string
	RemoteURL string
	// MetadataMaxAge and NotFoundCache are nil for the default.
	MetadataMaxAge *time.Duration
	NotFoundCache  *time.Duration
	// RemoteAuth is what a proxy sends its remote, nil for nothing; it is sealed and never read back.
	RemoteAuth *meta.RemoteCredentials
	// RemoteCertificate is the client certificate a proxy presents to its remote, nil for none.
	RemoteCertificate *CertificateChange
	AnonymousRead     bool
	CleanupUnusedDays int
	// MaxUploadBytes bounds an upload to a hosted repository; zero leaves the format's default.
	MaxUploadBytes int64
	Members        []string
	// SigningKey is the armored private key a hosted or group repository of a format that signs uses; empty, one
	// is generated with SigningAlgorithm, Ed25519 by default.
	SigningKey       string
	SigningAlgorithm string

	// keptStoreID is the blob store a repository already has, which a revoked grant does not take back.
	keptStoreID int64
	// keptUploadLimit is the limit a repository already has, which a ceiling lowered since does not take back.
	keptUploadLimit int64
}

// RepositorySettings is what may change on a repository; MetadataMaxAge and NotFoundCache are nil for the
// default.
type RepositorySettings struct {
	Type           string
	RemoteURL      string
	MetadataMaxAge *time.Duration
	NotFoundCache  *time.Duration
	// RemoteAuth is nil to keep a proxy's credentials, which are never read back, and of type RemoteNone to
	// remove them.
	RemoteAuth *meta.RemoteCredentials
	// RemoteCertificate is nil to keep a proxy's client certificate.
	RemoteCertificate *CertificateChange
	AnonymousRead     bool
	// CleanupUnusedDays is nil to keep the stored cleanup.
	CleanupUnusedDays *int
	// MaxUploadBytes is nil to keep the stored upload limit, and zero for the format's default.
	MaxUploadBytes *int64
}

// UpdateRepository replaces the settings of the repository called name, checked by the rules of its creation;
// its name, format, type, blob store and members stay as they are.
func (a *Admin) UpdateRepository(
	ctx context.Context,
	orgID int64,
	name string,
	settings RepositorySettings,
) (meta.Repository, error) {
	current, err := a.db.RepositoryByName(ctx, orgID, name)
	if err != nil {
		return meta.Repository{}, err
	}
	if settings.Type != string(current.Type) {
		return meta.Repository{}, Invalid("refusal.repository.type-fixed", "Name", name, "Type", current.Type)
	}
	spec := RepositorySpec{
		OrganizationID:    orgID,
		Name:              current.Name,
		Format:            current.Format,
		Type:              string(current.Type),
		RemoteURL:         settings.RemoteURL,
		MetadataMaxAge:    settings.MetadataMaxAge,
		NotFoundCache:     settings.NotFoundCache,
		RemoteAuth:        settings.RemoteAuth,
		RemoteCertificate: settings.RemoteCertificate,
		AnonymousRead:     settings.AnonymousRead,
		CleanupUnusedDays: current.CleanupUnusedDays,
		MaxUploadBytes:    current.MaxUploadBytes,
		keptStoreID:       current.BlobStoreID,
		keptUploadLimit:   current.MaxUploadBytes,
	}
	if settings.CleanupUnusedDays != nil {
		spec.CleanupUnusedDays = *settings.CleanupUnusedDays
	}
	if settings.MaxUploadBytes != nil {
		spec.MaxUploadBytes = *settings.MaxUploadBytes
	}
	repo, err := a.repository(ctx, spec)
	if err != nil {
		return meta.Repository{}, err
	}
	cert, err := spec.certificate()
	if err != nil {
		return meta.Repository{}, err
	}
	repo.ID = current.ID
	if err := a.db.UpdateRepository(ctx, repo); err != nil {
		return meta.Repository{}, err
	}
	repo.RemoteAuth, repo.RemoteCertificate = current.RemoteAuth, current.RemoteCertificate
	return a.setRemote(ctx, repo, spec, cert)
}

// certificate reads the client certificate spec sets, nil when it sets or keeps none.
func (spec RepositorySpec) certificate() (*meta.ClientCertificate, error) {
	if spec.RemoteCertificate == nil {
		return nil, nil
	}
	return clientCertificate(spec.RemoteCertificate, time.Now())
}

// setRemote stores the credentials and the client certificate spec gives repo, cert being the one it read, and
// returns repo as it then is.
func (a *Admin) setRemote(
	ctx context.Context,
	repo meta.Repository,
	spec RepositorySpec,
	cert *meta.ClientCertificate,
) (meta.Repository, error) {
	var err error
	if spec.RemoteAuth != nil {
		if repo.RemoteAuth, err = a.setRemoteAuth(ctx, repo, spec.RemoteAuth); err != nil {
			return repo, err
		}
	}
	if spec.RemoteCertificate != nil {
		repo.RemoteCertificate, err = a.setClientCertificate(ctx, repo, cert)
	}
	return repo, err
}

// setRemoteAuth stores the credentials repo sends its remote, or removes them for RemoteNone, and returns the
// type it then has.
func (a *Admin) setRemoteAuth(
	ctx context.Context,
	repo meta.Repository,
	creds *meta.RemoteCredentials,
) (string, error) {
	if creds.Type == RemoteNone {
		return "", a.db.SetRemoteCredentials(ctx, repo, nil)
	}
	return creds.Type, a.db.SetRemoteCredentials(ctx, repo, creds)
}

// RemoteNone is the type of credentials that removes a proxy's.
const RemoteNone = "none"

// checkRemoteAuth refuses credentials of an unknown type, missing a part, or holding what an HTTP header cannot.
func checkRemoteAuth(
	creds *meta.RemoteCredentials,
) error {
	if creds == nil {
		return nil
	}
	for _, v := range []string{creds.Username, creds.Password, creds.Token} {
		if strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return Invalid("refusal.remote-auth.control-characters")
		}
	}
	switch creds.Type {
	case meta.RemoteBasic:
		if creds.Username == "" || creds.Password == "" || creds.Token != "" || strings.Contains(creds.Username, ":") {
			return Invalid("refusal.remote-auth.basic")
		}
	case meta.RemoteBearer:
		if creds.Token == "" || creds.Username != "" || creds.Password != "" {
			return Invalid("refusal.remote-auth.bearer")
		}
	case RemoteNone:
		if *creds != (meta.RemoteCredentials{Type: RemoteNone}) {
			return Invalid("refusal.remote-auth.none")
		}
	default:
		return Invalid("refusal.remote-auth.type")
	}
	return nil
}

// CreateRepository checks spec, then creates the repository and, for a group, its members.
func (a *Admin) CreateRepository(
	ctx context.Context,
	spec RepositorySpec,
) (meta.Repository, error) {
	repo, err := a.repository(ctx, spec)
	if err != nil {
		return meta.Repository{}, err
	}
	var memberIDs []int64
	if repo.Type == meta.Group {
		if memberIDs, err = a.members(ctx, repo, spec.Members); err != nil {
			return meta.Repository{}, err
		}
	}
	cert, err := spec.certificate()
	if err != nil {
		return meta.Repository{}, err
	}
	// The key is checked, or generated, before anything is created.
	var key *signing.Key
	switch {
	case a.Signs(repo):
		if key, err = signingKey(repo, spec.SigningKey, spec.SigningAlgorithm, a.SigningAlgorithms(repo.Format)); err != nil {
			return meta.Repository{}, err
		}
	case spec.SigningKey != "" || spec.SigningAlgorithm != "":
		return meta.Repository{}, signsNothing(repo)
	}
	created, err := a.db.CreateRepository(ctx, repo)
	if err != nil {
		return meta.Repository{}, err
	}
	if created, err = a.setRemote(ctx, created, spec, cert); err != nil {
		// Undone as a failed signing key is, below.
		if undo := a.db.DeleteRepository(context.WithoutCancel(ctx), created.ID); undo != nil {
			return meta.Repository{}, errors.Join(err, undo)
		}
		return meta.Repository{}, err
	}
	if created.Type == meta.Group {
		if err := a.db.SetGroupMembers(ctx, created.ID, memberIDs); err != nil {
			return meta.Repository{}, err
		}
	}
	if key != nil {
		// The first key replaces none: no transition.
		if err = a.setSigningKey(ctx, created, key, 0); err != nil {
			// The creation is undone, even once the request is cancelled, so it can be retried; a crash in between
			// would leave the repository without a key, which replacing its key then gives.
			if undo := a.db.DeleteRepository(context.WithoutCancel(ctx), created.ID); undo != nil {
				return meta.Repository{}, errors.Join(err, undo)
			}
			return meta.Repository{}, err
		}
	}
	return created, nil
}

func (a *Admin) repository(
	ctx context.Context,
	spec RepositorySpec,
) (meta.Repository, error) {
	repo := meta.Repository{
		OrganizationID:    spec.OrganizationID,
		Name:              spec.Name,
		Format:            spec.Format,
		Type:              meta.RepositoryType(spec.Type),
		RemoteURL:         spec.RemoteURL,
		MetadataMaxAge:    DefaultMetadataMaxAge,
		AnonymousRead:     spec.AnonymousRead,
		NotFoundCache:     DefaultNotFoundCache,
		CleanupUnusedDays: spec.CleanupUnusedDays,
		MaxUploadBytes:    spec.MaxUploadBytes,
	}
	if !ValidName(spec.Name) {
		return repo, Invalid("refusal.repository.name-pattern", "Name", spec.Name, "Pattern", NamePattern)
	}
	if !a.svc.HasFormat(spec.Format) {
		return repo, Invalid("refusal.repository.unknown-format", "Format", spec.Format)
	}
	if repo.Type == meta.Group && !a.svc.Groups(spec.Format) {
		return repo, Invalid("refusal.repository.no-group", "Format", spec.Format)
	}
	if spec.CleanupUnusedDays < 0 || spec.CleanupUnusedDays > MaxCleanupUnusedDays {
		return repo, Invalid("refusal.repository.cleanup-range", "Max", MaxCleanupUnusedDays)
	}
	if err := a.checkUploadLimit(spec); err != nil {
		return repo, err
	}
	if spec.MetadataMaxAge != nil {
		if err := checkMetadataMaxAge(*spec.MetadataMaxAge); err != nil {
			return repo, err
		}
		repo.MetadataMaxAge = *spec.MetadataMaxAge
	}
	if spec.NotFoundCache != nil {
		if *spec.NotFoundCache < 0 || *spec.NotFoundCache > MaxMetadataMaxAge {
			return repo, errNotFoundCache()
		}
		repo.NotFoundCache = *spec.NotFoundCache
	}
	if err := checkShape(spec); err != nil {
		return repo, err
	}
	if repo.Type == meta.Group {
		return repo, nil
	}
	if spec.keptStoreID != 0 {
		repo.BlobStoreID = spec.keptStoreID
		return repo, nil
	}
	stores, err := a.db.UsableBlobStores(ctx, spec.OrganizationID)
	if err != nil {
		return repo, err
	}
	for _, s := range stores {
		if s.Name == spec.BlobStore {
			repo.BlobStoreID = s.ID
		}
	}
	if repo.BlobStoreID == 0 {
		return repo, Invalid("refusal.repository.unknown-blob-store", "Name", spec.BlobStore)
	}
	return repo, nil
}

// UploadLimit is the size an upload to repo may reach, as the repository serves it.
func (a *Admin) UploadLimit(
	repo meta.Repository,
) int64 {
	return a.svc.UploadLimit(repo)
}

// checkUploadLimit refuses a negative limit, and a new one past the instance's ceiling: a limit already set
// stays through other changes, the ceiling capping it as it serves.
func (a *Admin) checkUploadLimit(
	spec RepositorySpec,
) error {
	switch {
	case spec.MaxUploadBytes < 0:
		return Invalid("refusal.repository.upload-limit-negative")
	case a.storage.MaxUpload > 0 && spec.MaxUploadBytes > a.storage.MaxUpload && spec.MaxUploadBytes != spec.keptUploadLimit:
		return Invalid("refusal.repository.upload-limit-max", "Max", a.storage.MaxUpload)
	}
	return nil
}

// checkShape enforces which fields each repository type takes.
func checkShape(
	spec RepositorySpec,
) error {
	if spec.MaxUploadBytes > 0 && meta.RepositoryType(spec.Type) != meta.Hosted {
		return Invalid("refusal.repository.upload-limit-hosted")
	}
	if (spec.NotFoundCache != nil || spec.RemoteAuth != nil || spec.RemoteCertificate != nil) && meta.RepositoryType(spec.Type) != meta.Proxy {
		return Invalid("refusal.repository.proxy-only")
	}
	if err := checkRemoteAuth(spec.RemoteAuth); err != nil {
		return err
	}
	switch meta.RepositoryType(spec.Type) {
	case meta.Hosted, meta.Proxy:
		if len(spec.Members) > 0 {
			return Invalid("refusal.repository.members-group-only")
		}
	case meta.Group:
		if spec.BlobStore != "" || spec.RemoteURL != "" {
			return Invalid("refusal.repository.group-shape")
		}
		return nil
	default:
		return Invalid("refusal.repository.type")
	}
	if meta.RepositoryType(spec.Type) == meta.Hosted {
		if spec.RemoteURL != "" {
			return Invalid("refusal.repository.remote-proxy-only")
		}
		return nil
	}
	u, err := url.Parse(spec.RemoteURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Invalid("refusal.repository.remote-url", "URL", spec.RemoteURL)
	}
	return nil
}

// members resolves the member names of a group: existing repositories of its format, other than itself.
func (a *Admin) members(
	ctx context.Context,
	group meta.Repository,
	names []string,
) ([]int64, error) {
	ids := make([]int64, 0, len(names))
	for _, name := range names {
		// Looked up in the group's organization only: a repository of another one is unknown here.
		m, err := a.db.RepositoryByName(ctx, group.OrganizationID, name)
		if err != nil {
			return nil, Invalid("refusal.group.member-unknown", "Name", name, "Detail", err.Error())
		}
		if err := memberRefusal(group, m); err != nil {
			return nil, err
		}
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// memberRefusal says why m cannot be a member of group, or nil when it can.
func memberRefusal(
	group meta.Repository,
	m meta.Repository,
) error {
	if m.Format != group.Format {
		return Invalid("refusal.group.member-format", "Name", m.Name, "Format", m.Format, "GroupFormat", group.Format)
	}
	if m.Name == group.Name {
		return Invalid("refusal.group.member-itself")
	}
	return nil
}

// Candidates names the repositories group may take as members, in its organization; a group still to create
// has no name yet.
func (a *Admin) Candidates(
	ctx context.Context,
	group meta.Repository,
) ([]string, error) {
	repos, err := a.db.Repositories(ctx, group.OrganizationID)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range repos {
		if memberRefusal(group, r) == nil {
			names = append(names, r.Name)
		}
	}
	return names, nil
}

// SetMembers replaces the members of a group of the organization orgID, in resolution order.
func (a *Admin) SetMembers(
	ctx context.Context,
	orgID int64,
	groupName string,
	names []string,
) (meta.Repository, error) {
	group, err := a.db.RepositoryByName(ctx, orgID, groupName)
	if err != nil {
		return meta.Repository{}, err
	}
	if group.Type != meta.Group {
		return meta.Repository{}, Invalid("refusal.group.not-a-group", "Name", group.Name)
	}
	ids, err := a.members(ctx, group, names)
	if err != nil {
		return meta.Repository{}, err
	}
	return group, a.db.SetGroupMembers(ctx, group.ID, ids)
}

// DeleteRepository removes the repository called name with its components and assets, and takes it out of
// the groups it belongs to; its blobs wait for the orphan purge.
func (a *Admin) DeleteRepository(
	ctx context.Context,
	orgID int64,
	name string,
) error {
	repo, err := a.db.RepositoryByName(ctx, orgID, name)
	if err != nil {
		return err
	}
	return a.db.DeleteRepository(ctx, repo.ID)
}

// CreateUser checks the name and the password length, then creates the user.
func (a *Admin) CreateUser(
	ctx context.Context,
	username string,
	password string,
	isAdmin bool,
) error {
	if !ValidName(username) {
		return Invalid("refusal.user.username-pattern", "Name", username, "Pattern", NamePattern)
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	_, err := a.auth.CreateUser(ctx, username, password, isAdmin)
	return err
}

// UserChange is what a platform administrator changes of an account: whether it administers the platform, its
// password when given, and whether it is disabled when given.
type UserChange struct {
	Admin    bool
	Password *string
	Disabled *bool
}

// UpdateUser applies change to the user called username, on behalf of caller, who may not disable their own
// account: an administrator would lock themselves out.
func (a *Admin) UpdateUser(
	ctx context.Context,
	caller auth.Principal,
	username string,
	change UserChange,
) (auth.Principal, error) {
	if change.Password != nil {
		if err := checkPassword(*change.Password); err != nil {
			return auth.Principal{}, err
		}
	}
	user, err := a.auth.UserByName(ctx, username)
	if err != nil {
		return auth.Principal{}, err
	}
	if change.Disabled != nil && *change.Disabled && user.UserID == caller.UserID {
		return auth.Principal{}, Invalid("refusal.user.disable-self")
	}
	if err := a.auth.UpdateUser(ctx, user.UserID, change.Admin, change.Password, change.Disabled); err != nil {
		return auth.Principal{}, err
	}
	user.PlatformAdmin = change.Admin
	if change.Disabled != nil {
		user.Disabled = *change.Disabled
	}
	return user, nil
}

// DeleteUser removes the user called username, with their tokens and permissions.
func (a *Admin) DeleteUser(
	ctx context.Context,
	username string,
) error {
	user, err := a.auth.UserByName(ctx, username)
	if err != nil {
		return err
	}
	return a.auth.DeleteUser(ctx, user.UserID)
}

// IssueToken checks the name and the expiry, then issues the caller a token reaching the organization slug org,
// one they see, and those below it; it returns the token's value. Only a password or a web session may issue
// one: a stolen token must not outlive itself through another.
func (a *Admin) IssueToken(
	ctx context.Context,
	caller auth.Principal,
	org string,
	name string,
	expiresAt *time.Time,
) (string, error) {
	if caller.Via != auth.ByPassword && caller.Via != auth.BySession {
		return "", fmt.Errorf("issue a token with %q: %w", caller.Via, core.ErrForbidden)
	}
	if !ValidName(name) {
		return "", Invalid("refusal.token.name-pattern", "Name", name, "Pattern", NamePattern)
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return "", Invalid("refusal.token.expiry-past")
	}
	seen, err := a.auth.Organizations(ctx, caller)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(seen, func(o auth.OrganizationRole) bool {
		return o.Slug == org
	})
	if i < 0 {
		return "", Invalid("refusal.token.organization-not-yours", "Slug", org)
	}
	return a.auth.CreateToken(ctx, caller.UserID, seen[i].ID, name, expiresAt)
}

// starter is the public registry a starter set proxies and the prefix of its repository names.
type starter struct {
	prefix string
	remote string
}

var starters = map[string]starter{
	"maven2": {prefix: "maven", remote: "https://repo1.maven.org/maven2/"},
	"npm":    {prefix: "npm", remote: "https://registry.npmjs.org/"},
	"pypi":   {prefix: "pypi", remote: "https://pypi.org"},
	"docker": {prefix: "docker", remote: "https://registry-1.docker.io"},
	"go":     {prefix: "go", remote: "https://proxy.golang.org"},
	"r":      {prefix: "r", remote: "https://cloud.r-project.org"},
	// conda-forge, the community channel: Anaconda's own, defaults, has terms of its own for organizations.
	"conda":    {prefix: "conda", remote: "https://conda.anaconda.org/conda-forge"},
	"composer": {prefix: "composer", remote: "https://repo.packagist.org"},
	"cargo":    {prefix: "cargo", remote: "https://index.crates.io"},
	"nuget":    {prefix: "nuget", remote: "https://api.nuget.org/v3/index.json"},
	"conan":    {prefix: "conan", remote: "https://center2.conan.io"},
	"rubygems": {prefix: "rubygems", remote: "https://rubygems.org"},
	"apt":      {prefix: "apt", remote: "https://deb.debian.org/debian"},
	// One repository of one release and architecture, as a Yum remote is: AppStream or another architecture is a
	// proxy of its own.
	"yum":       {prefix: "yum", remote: "https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os"},
	"terraform": {prefix: "terraform", remote: "https://registry.terraform.io"},
	"alpine":    {prefix: "alpine", remote: "https://dl-cdn.alpinelinux.org/alpine"},
	// The Hub: its API, the address of each file, and the Xet service it names, the chunks of large files.
	"huggingface": {prefix: "huggingface", remote: "https://huggingface.co"},
}

// StarterNames are the repositories a starter set creates for a format.
type StarterNames struct {
	Hosted string
	Proxy  string
	Group  string
}

func (s starter) names() StarterNames {
	return StarterNames{Hosted: s.prefix + "-hosted", Proxy: s.prefix + "-proxy", Group: s.prefix + "-all"}
}

// StarterNamesFor names the starter set of format; ok is false for a format without public registry.
func StarterNamesFor(
	format string,
) (StarterNames, bool) {
	st, ok := starters[format]
	return st.names(), ok
}

// Starter names the starter set CreateStarterSet would create for format; ok is false unless the format is
// served and has a public registry.
func (a *Admin) Starter(
	format string,
) (StarterNames, bool) {
	names, ok := StarterNamesFor(format)
	if !ok || !a.svc.HasFormat(format) {
		return StarterNames{}, false
	}
	if !a.svc.Groups(format) {
		names.Group = ""
	}
	return names, true
}

// CreateStarterSet creates, for a format, the usual trio in blobStore: <prefix>-hosted for what is
// published, <prefix>-proxy of the public registry and <prefix>-all grouping both, hosted first; a format
// without group gets the first two only. A name already taken creates nothing; a failure after the first
// creation, such as a concurrent request taking a name, leaves the repositories created so far. It returns the
// last one created: the group, or the proxy.
func (a *Admin) CreateStarterSet(
	ctx context.Context,
	orgID int64,
	format string,
	blobStore string,
) (meta.Repository, error) {
	n, served := a.Starter(format)
	if !served {
		return meta.Repository{}, Invalid("refusal.starter.unknown-format", "Format", format)
	}
	st := starters[format]
	specs := []RepositorySpec{
		{OrganizationID: orgID, Name: n.Hosted, Format: format, Type: string(meta.Hosted), BlobStore: blobStore},
		{OrganizationID: orgID, Name: n.Proxy, Format: format, Type: string(meta.Proxy), BlobStore: blobStore, RemoteURL: st.remote},
	}
	if n.Group != "" {
		specs = append(specs, RepositorySpec{
			OrganizationID: orgID,
			Name:           n.Group,
			Format:         format,
			Type:           string(meta.Group),
			Members:        []string{n.Hosted, n.Proxy},
		})
	}
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	taken, err := a.db.TakenRepositoryNames(ctx, orgID, names)
	if err != nil {
		return meta.Repository{}, err
	}
	if len(taken) > 0 {
		return meta.Repository{}, Invalid("refusal.starter.taken", "Names", strings.Join(taken, ", "))
	}
	var group meta.Repository
	for _, s := range specs {
		if group, err = a.CreateRepository(ctx, s); err != nil {
			return meta.Repository{}, err
		}
	}
	return group, nil
}

// Grant gives a member of the organization orgID read or write on one of its repositories, both named.
func (a *Admin) Grant(
	ctx context.Context,
	orgID int64,
	repository string,
	username string,
	p auth.Permission,
) error {
	if !slices.Contains(auth.Permissions, p) {
		return Invalid("refusal.permission.unknown", "Permissions", fmt.Sprint(auth.Permissions))
	}
	repo, user, err := a.subjects(ctx, orgID, repository, username)
	if err != nil {
		return err
	}
	return a.auth.Grant(ctx, user.UserID, repo.ID, p)
}

// Permissions lists who holds a permission on the repository called name of the organization orgID.
func (a *Admin) Permissions(
	ctx context.Context,
	orgID int64,
	name string,
) ([]auth.UserPermission, error) {
	repo, err := a.db.RepositoryByName(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	return a.auth.Permissions(ctx, repo.ID)
}

// Permission returns the permission of a member on a repository of the organization orgID, both named, or
// meta.ErrNotFound.
func (a *Admin) Permission(
	ctx context.Context,
	orgID int64,
	repository string,
	username string,
) (auth.Permission, error) {
	repo, user, err := a.subjects(ctx, orgID, repository, username)
	if err != nil {
		return "", err
	}
	return a.auth.Permission(ctx, user.UserID, repo.ID)
}

// Revoke removes the permission of a member on a repository of the organization orgID, both named.
func (a *Admin) Revoke(
	ctx context.Context,
	orgID int64,
	repository string,
	username string,
) error {
	repo, user, err := a.subjects(ctx, orgID, repository, username)
	if err != nil {
		return err
	}
	return a.auth.Revoke(ctx, user.UserID, repo.ID)
}

// subjects finds a repository of the organization orgID and a user who is a member of it; a user who is not
// is not found either, so an organization learns nothing of the accounts outside it.
func (a *Admin) subjects(
	ctx context.Context,
	orgID int64,
	repository string,
	username string,
) (meta.Repository, auth.Principal, error) {
	repo, err := a.db.RepositoryByName(ctx, orgID, repository)
	if err != nil {
		return meta.Repository{}, auth.Principal{}, err
	}
	user, err := a.member(ctx, orgID, username)
	if err != nil {
		return meta.Repository{}, auth.Principal{}, err
	}
	return repo, user, nil
}

// member finds the member of the organization orgID called username.
func (a *Admin) member(
	ctx context.Context,
	orgID int64,
	username string,
) (auth.Principal, error) {
	m, err := a.db.MemberByName(ctx, orgID, username)
	if err != nil {
		return auth.Principal{}, err
	}
	return auth.Principal{UserID: m.UserID, Username: m.Username}, nil
}
