// SPDX-License-Identifier: EUPL-1.2

// Package admin holds the administration rules shared by the REST API and the web interface:
// what a valid repository, group, user or permission is, and how it is created.
package admin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// ErrInvalid marks a request the caller must correct.
var ErrInvalid = errors.New("invalid request")

// Invalid builds an ErrInvalid with its reason.
func Invalid(
	format string,
	args ...any,
) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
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

// minPassword is the shortest password a user may be given.
const minPassword = 12

// checkPassword counts characters, not bytes, as the contract's minLength does.
func checkPassword(
	password string,
) error {
	if utf8.RuneCountInString(password) < minPassword {
		return Invalid("password must have at least %d characters", minPassword)
	}
	return nil
}

// defaultMetadataMaxAge is how long a proxy trusts a cached index when the request sets none.
const defaultMetadataMaxAge = 24 * time.Hour

// MaxMetadataMaxAge bounds how long a proxy trusts a cached index.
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

func errMetadataMaxAge() error {
	return Invalid("the index max age must be from 0 to a year (%d hours, %d seconds)", int(MaxMetadataMaxAge/time.Hour), int(MaxMetadataMaxAge/time.Second))
}

// Admin applies the administration rules.
type Admin struct {
	db   *meta.DB
	auth *auth.Service
	svc  *core.Service
}

// New builds the rules over the metadata, the users and the served formats.
func New(
	db *meta.DB,
	authn *auth.Service,
	svc *core.Service,
) *Admin {
	return &Admin{db: db, auth: authn, svc: svc}
}

// RepositorySpec describes a repository to create, by names rather than ids.
type RepositorySpec struct {
	Name      string
	Format    string
	Type      string
	BlobStore string
	RemoteURL string
	// MetadataMaxAge is nil for the default.
	MetadataMaxAge    *time.Duration
	AnonymousRead     bool
	CleanupUnusedDays int
	Members           []string
}

// RepositorySettings is what may change on a repository; MetadataMaxAge is nil for the default.
type RepositorySettings struct {
	Type              string
	RemoteURL         string
	MetadataMaxAge    *time.Duration
	AnonymousRead     bool
	CleanupUnusedDays int
}

// UpdateRepository replaces the settings of the repository called name, checked by the rules of its creation;
// its name, format, type, blob store and members stay as they are.
func (a *Admin) UpdateRepository(
	ctx context.Context,
	name string,
	settings RepositorySettings,
) (meta.Repository, error) {
	current, err := a.db.RepositoryByName(ctx, name)
	if err != nil {
		return meta.Repository{}, err
	}
	if settings.Type != string(current.Type) {
		return meta.Repository{}, Invalid("repository %s is %s and its type never changes", name, current.Type)
	}
	spec := RepositorySpec{
		Name:              current.Name,
		Format:            current.Format,
		Type:              string(current.Type),
		RemoteURL:         settings.RemoteURL,
		MetadataMaxAge:    settings.MetadataMaxAge,
		AnonymousRead:     settings.AnonymousRead,
		CleanupUnusedDays: settings.CleanupUnusedDays,
	}
	if current.Type != meta.Group {
		store, err := a.db.BlobStore(ctx, current.BlobStoreID)
		if err != nil {
			return meta.Repository{}, err
		}
		spec.BlobStore = store.Name
	}
	repo, err := a.repository(ctx, spec)
	if err != nil {
		return meta.Repository{}, err
	}
	repo.ID = current.ID
	if err := a.db.UpdateRepository(ctx, repo); err != nil {
		return meta.Repository{}, err
	}
	return repo, nil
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
	created, err := a.db.CreateRepository(ctx, repo)
	if err != nil {
		return meta.Repository{}, err
	}
	if created.Type == meta.Group {
		if err := a.db.SetGroupMembers(ctx, created.ID, memberIDs); err != nil {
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
		Name:              spec.Name,
		Format:            spec.Format,
		Type:              meta.RepositoryType(spec.Type),
		RemoteURL:         spec.RemoteURL,
		MetadataMaxAge:    defaultMetadataMaxAge,
		AnonymousRead:     spec.AnonymousRead,
		CleanupUnusedDays: spec.CleanupUnusedDays,
	}
	if !ValidName(spec.Name) {
		return repo, Invalid("name %q must match %s", spec.Name, NamePattern)
	}
	if !a.svc.HasFormat(spec.Format) {
		return repo, Invalid("unknown format %q", spec.Format)
	}
	if spec.CleanupUnusedDays < 0 || spec.CleanupUnusedDays > MaxCleanupUnusedDays {
		return repo, Invalid("cleanup_unused_days must be from 0 to %d", MaxCleanupUnusedDays)
	}
	if spec.MetadataMaxAge != nil {
		if err := checkMetadataMaxAge(*spec.MetadataMaxAge); err != nil {
			return repo, err
		}
		repo.MetadataMaxAge = *spec.MetadataMaxAge
	}
	if err := checkShape(spec); err != nil {
		return repo, err
	}
	if repo.Type == meta.Group {
		return repo, nil
	}
	stores, err := a.db.BlobStores(ctx)
	if err != nil {
		return repo, err
	}
	for _, s := range stores {
		if s.Name == spec.BlobStore {
			repo.BlobStoreID = s.ID
		}
	}
	if repo.BlobStoreID == 0 {
		return repo, Invalid("unknown blob store %q", spec.BlobStore)
	}
	return repo, nil
}

// checkShape enforces which fields each repository type takes.
func checkShape(
	spec RepositorySpec,
) error {
	switch meta.RepositoryType(spec.Type) {
	case meta.Hosted, meta.Proxy:
		if len(spec.Members) > 0 {
			return Invalid("only a group has members")
		}
	case meta.Group:
		if spec.BlobStore != "" || spec.RemoteURL != "" {
			return Invalid("a group has neither blob store nor remote")
		}
		return nil
	default:
		return Invalid("type must be hosted, proxy or group")
	}
	if meta.RepositoryType(spec.Type) == meta.Hosted {
		if spec.RemoteURL != "" {
			return Invalid("only a proxy has a remote")
		}
		return nil
	}
	u, err := url.Parse(spec.RemoteURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Invalid("remote_url %q must be an absolute http(s) URL", spec.RemoteURL)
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
		m, err := a.db.RepositoryByName(ctx, name)
		if err != nil {
			return nil, Invalid("member %s: %v", name, err)
		}
		if m.Format != group.Format {
			return nil, Invalid("member %s is %s, the group is %s", name, m.Format, group.Format)
		}
		if m.Name == group.Name {
			return nil, Invalid("a group cannot contain itself")
		}
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// SetMembers replaces the members of a group, in resolution order.
func (a *Admin) SetMembers(
	ctx context.Context,
	groupName string,
	names []string,
) (meta.Repository, error) {
	group, err := a.db.RepositoryByName(ctx, groupName)
	if err != nil {
		return meta.Repository{}, err
	}
	if group.Type != meta.Group {
		return meta.Repository{}, Invalid("%s is not a group", group.Name)
	}
	ids, err := a.members(ctx, group, names)
	if err != nil {
		return meta.Repository{}, err
	}
	return group, a.db.SetGroupMembers(ctx, group.ID, ids)
}

// DeleteRepository removes the repository called name with its components and assets; its blobs wait for
// the orphan purge, and a repository still in a group is refused, naming the groups.
func (a *Admin) DeleteRepository(
	ctx context.Context,
	name string,
) error {
	repo, err := a.db.RepositoryByName(ctx, name)
	if err != nil {
		return err
	}
	err = a.db.DeleteRepository(ctx, repo.ID)
	if !errors.Is(err, meta.ErrConflict) {
		return err
	}
	groups, err := a.groupsOf(ctx, name)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: repository %s is a member of %s: remove it from the group first", meta.ErrConflict, name, strings.Join(groups, ", "))
}

// groupsOf names the groups that have the repository called name among their members.
func (a *Admin) groupsOf(
	ctx context.Context,
	name string,
) ([]string, error) {
	repos, err := a.db.Repositories(ctx)
	if err != nil {
		return nil, err
	}
	members, err := a.db.GroupMemberNames(ctx)
	if err != nil {
		return nil, err
	}
	var groups []string
	for _, r := range repos {
		if slices.Contains(members[r.ID], name) {
			groups = append(groups, r.Name)
		}
	}
	return groups, nil
}

// CreateUser checks the name and the password length, then creates the user.
func (a *Admin) CreateUser(
	ctx context.Context,
	username string,
	password string,
	isAdmin bool,
) error {
	if !ValidName(username) {
		return Invalid("username %q must match %s", username, NamePattern)
	}
	if err := checkPassword(password); err != nil {
		return err
	}
	_, err := a.auth.CreateUser(ctx, username, password, isAdmin)
	return err
}

// UpdateUser sets whether the user called username is an administrator and, when password is given, replaces it.
func (a *Admin) UpdateUser(
	ctx context.Context,
	username string,
	isAdmin bool,
	password *string,
) (auth.Principal, error) {
	if password != nil {
		if err := checkPassword(*password); err != nil {
			return auth.Principal{}, err
		}
	}
	user, err := a.auth.UserByName(ctx, username)
	if err != nil {
		return auth.Principal{}, err
	}
	if err := a.auth.UpdateUser(ctx, user.UserID, isAdmin, password); err != nil {
		return auth.Principal{}, err
	}
	user.Admin = isAdmin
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

// IssueToken checks the name and the expiry, then issues a token to the caller and returns its value.
// Only a password or a web session may issue one: a stolen token must not outlive itself through another.
func (a *Admin) IssueToken(
	ctx context.Context,
	caller auth.Principal,
	name string,
	expiresAt *time.Time,
) (string, error) {
	if caller.Via != auth.ByPassword && caller.Via != auth.BySession {
		return "", fmt.Errorf("issue a token with %q: %w", caller.Via, core.ErrForbidden)
	}
	if !ValidName(name) {
		return "", Invalid("name %q must match %s", name, NamePattern)
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return "", Invalid("expires_at must be in the future")
	}
	return a.auth.CreateToken(ctx, caller.UserID, name, expiresAt)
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

// StarterFormats lists, sorted, the served formats CreateStarterSet knows a public registry for.
func (a *Admin) StarterFormats() []string {
	formats := make([]string, 0, len(starters))
	for f := range starters {
		if a.svc.HasFormat(f) {
			formats = append(formats, f)
		}
	}
	slices.Sort(formats)
	return formats
}

// CreateStarterSet creates, for a format, the usual trio in blobStore: <prefix>-hosted for what is
// published, <prefix>-proxy of the public registry and <prefix>-all grouping both, hosted first.
// A name already taken creates nothing; a failure after the first creation, such as a concurrent
// request taking a name, leaves the repositories created so far. It returns the group.
func (a *Admin) CreateStarterSet(
	ctx context.Context,
	format string,
	blobStore string,
) (meta.Repository, error) {
	st, ok := starters[format]
	if !ok {
		return meta.Repository{}, Invalid("no starter set for format %q", format)
	}
	n := st.names()
	specs := []RepositorySpec{
		{Name: n.Hosted, Format: format, Type: string(meta.Hosted), BlobStore: blobStore},
		{Name: n.Proxy, Format: format, Type: string(meta.Proxy), BlobStore: blobStore, RemoteURL: st.remote},
		{Name: n.Group, Format: format, Type: string(meta.Group), Members: []string{n.Hosted, n.Proxy}},
	}
	taken, err := a.db.TakenRepositoryNames(ctx, []string{n.Hosted, n.Proxy, n.Group})
	if err != nil {
		return meta.Repository{}, err
	}
	if len(taken) > 0 {
		return meta.Repository{}, Invalid("repository %s already exists", strings.Join(taken, ", "))
	}
	var group meta.Repository
	for _, s := range specs {
		if group, err = a.CreateRepository(ctx, s); err != nil {
			return meta.Repository{}, err
		}
	}
	return group, nil
}

// Grant gives a user read or write on a repository, both named.
func (a *Admin) Grant(
	ctx context.Context,
	repository string,
	username string,
	p auth.Permission,
) error {
	if p != auth.Read && p != auth.Write {
		return Invalid("permission must be %s or %s", auth.Read, auth.Write)
	}
	repo, user, err := a.subjects(ctx, repository, username)
	if err != nil {
		return err
	}
	return a.auth.Grant(ctx, user.UserID, repo.ID, p)
}

// Permissions lists who holds a permission on the repository called name.
func (a *Admin) Permissions(
	ctx context.Context,
	name string,
) ([]auth.UserPermission, error) {
	repo, err := a.db.RepositoryByName(ctx, name)
	if err != nil {
		return nil, err
	}
	return a.auth.Permissions(ctx, repo.ID)
}

// Permission returns the permission of a user on a repository, both named, or meta.ErrNotFound.
func (a *Admin) Permission(
	ctx context.Context,
	repository string,
	username string,
) (auth.Permission, error) {
	repo, user, err := a.subjects(ctx, repository, username)
	if err != nil {
		return "", err
	}
	return a.auth.Permission(ctx, user.UserID, repo.ID)
}

// Revoke removes the permission of a user on a repository, both named.
func (a *Admin) Revoke(
	ctx context.Context,
	repository string,
	username string,
) error {
	repo, user, err := a.subjects(ctx, repository, username)
	if err != nil {
		return err
	}
	return a.auth.Revoke(ctx, user.UserID, repo.ID)
}

func (a *Admin) subjects(
	ctx context.Context,
	repository string,
	username string,
) (meta.Repository, auth.Principal, error) {
	repo, err := a.db.RepositoryByName(ctx, repository)
	if err != nil {
		return meta.Repository{}, auth.Principal{}, err
	}
	user, err := a.auth.UserByName(ctx, username)
	if err != nil {
		return meta.Repository{}, auth.Principal{}, err
	}
	return repo, user, nil
}
