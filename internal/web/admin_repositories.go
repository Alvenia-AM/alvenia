// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/bytesize"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// repositoryRow is a repository as the lists show it; Usage is nil for a group, which holds nothing.
type repositoryRow struct {
	meta.Repository
	BlobStore string
	Usage     *meta.Usage
}

type repositoriesData struct {
	Rows    []repositoryRow
	Pager   pager
	Query   string
	Type    string
	Format  string
	Formats []string
}

// Filtered tells whether the link narrows the list, so an empty page means no match rather than no repository.
func (d repositoriesData) Filtered() bool {
	return d.Query != "" || d.Type != "" || d.Format != ""
}

// rows describes the repositories of a page with the name of their blob store and what they hold.
func (a *Admin) rows(
	r *http.Request,
	repos []meta.Repository,
) ([]repositoryRow, error) {
	ctx := r.Context()
	stores, err := a.ui.db.BlobStores(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(stores))
	for _, s := range stores {
		names[s.ID] = s.Name
	}
	ids := make([]int64, 0, len(repos))
	for _, repo := range repos {
		ids = append(ids, repo.ID)
	}
	usage, err := a.ui.db.RepositoryUsage(ctx, ids)
	if err != nil {
		return nil, err
	}
	rows := make([]repositoryRow, 0, len(repos))
	for _, repo := range repos {
		row := repositoryRow{Repository: repo, BlobStore: names[repo.BlobStoreID]}
		if repo.Type != meta.Group {
			u := usage[repo.ID]
			row.Usage = &u
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// loadRepositories lists the page of the repositories that match the search, type and format of the link.
func (a *Admin) loadRepositories(
	r *http.Request,
) (any, error) {
	q := r.URL.Query()
	data := repositoriesData{
		Query:   queryOf(r),
		Type:    q.Get("type"),
		Format:  q.Get("format"),
		Formats: a.formats,
	}
	filter := meta.RepositoryFilter{Name: data.Query, Type: data.Type, Format: data.Format}
	page, err := a.ui.db.RepositoriesPage(r.Context(), org(r).ID, filter, windowOf(r))
	if err != nil {
		return nil, err
	}
	if data.Rows, err = a.rows(r, page.Rows); err != nil {
		return nil, err
	}
	data.Pager = newPager(r, page, "repositories")
	return data, nil
}

func (a *Admin) repositories(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-repositories", a.loadRepositories, "")
}

// newRepositoryData leads the creation in three steps: the format, then the type, then the settings.
type newRepositoryData struct {
	Formats    []string
	Format     string
	Type       meta.RepositoryType
	Starter    *admin.StarterNames
	BlobStores []meta.BlobStore
	// Candidates are the repositories of the format a group may take as members.
	Candidates []string
	Age        ageField
	NotFound   ageField
	// UploadLimit is the default limit of an upload in the chosen format.
	UploadLimit int64
	// Signs is true when the repository to create signs its indexes, so takes a signing key of KeyFields.
	Signs     bool
	KeyFields keyFields
	// Types are those the format offers.
	Types []typeInfo
	// Form is what a refused form sent, shown again so nothing is typed twice.
	Form url.Values
}

// loadNewRepository reads the format and type chosen so far, from the link or the form sent back.
func (a *Admin) loadNewRepository(
	r *http.Request,
) (any, error) {
	format := r.FormValue("format")
	data := newRepositoryData{Formats: a.formats, Form: r.PostForm}
	if !slices.Contains(a.formats, format) {
		return data, nil
	}
	data.Format = format
	if names, ok := a.rules.Starter(format); ok {
		data.Starter = &names
	}
	stores, err := a.rules.UsableBlobStores(r.Context(), org(r).ID)
	if err != nil {
		return nil, err
	}
	data.BlobStores = stores
	for _, info := range repositoryTypes {
		if info.Name != meta.Group || a.rules.Groups(format) {
			data.Types = append(data.Types, info)
		}
	}
	t := meta.RepositoryType(r.FormValue("type"))
	if slices.ContainsFunc(data.Types, func(info typeInfo) bool {
		return info.Name == t
	}) {
		data.Type = t
	}
	if data.Type == meta.Group {
		if data.Candidates, err = a.rules.Candidates(r.Context(), meta.Repository{OrganizationID: org(r).ID, Format: format}); err != nil {
			return nil, err
		}
	}
	data.Age = newAgeField(admin.DefaultMetadataMaxAge)
	data.NotFound = newAgeField(admin.DefaultNotFoundCache)
	data.UploadLimit = a.rules.UploadLimit(meta.Repository{Format: format})
	data.Signs = data.Type != "" && a.rules.Signs(meta.Repository{Format: format, Type: data.Type})
	data.KeyFields = keyFields{Algorithms: a.rules.SigningAlgorithms(format)}
	return data, nil
}

// keyFields are the algorithms a signing key may be generated with, the format's, and the one chosen.
type keyFields struct {
	Algorithms []signing.Algorithm
	Chosen     string
}

// With is f with chosen as the algorithm chosen, as a refused form sent it.
func (f keyFields) With(
	chosen string,
) keyFields {
	f.Chosen = chosen
	return f
}

func (a *Admin) newRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-repository-new", a.loadNewRepository, "")
}

func (a *Admin) createRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	spec := admin.RepositorySpec{
		OrganizationID: org(r).ID,
		Name:           strings.TrimSpace(r.PostFormValue("name")),
		Format:         r.PostFormValue("format"),
		Type:           r.PostFormValue("type"),
		AnonymousRead:  r.PostFormValue("anonymous_read") == "on",
	}
	key := formSigningKey(r)
	spec.SigningKey, spec.SigningAlgorithm = key.Key, key.Algorithm
	var err error
	switch meta.RepositoryType(spec.Type) {
	case meta.Group:
		spec.Members = formList(r, "members")
	case meta.Proxy:
		spec.RemoteURL = strings.TrimSpace(r.PostFormValue("remote_url"))
		spec.RemoteAuth = formRemoteAuth(r)
		spec.RemoteCertificate = formCertificate(r)
		if spec.MetadataMaxAge, err = formAge(r); err == nil {
			spec.NotFoundCache, err = formNotFoundCache(r)
		}
		fallthrough
	default:
		spec.BlobStore = r.PostFormValue("blob_store")
	}
	if err == nil && spec.Type == string(meta.Hosted) {
		spec.MaxUploadBytes, err = formUploadLimit(r)
	}
	if err == nil {
		_, err = a.rules.CreateRepository(r.Context(), spec)
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+spec.Name, "created", "admin-repository-new", a.loadNewRepository)
}

// formSigningKey reads the signing key a form gives: the armored key pasted, or, without one, the algorithm of
// the key to generate.
func formSigningKey(
	r *http.Request,
) admin.SigningKeyChange {
	key := strings.TrimSpace(r.PostFormValue("signing_key"))
	if key != "" {
		return admin.SigningKeyChange{Key: key}
	}
	return admin.SigningKeyChange{Algorithm: r.PostFormValue("signing_algorithm")}
}

// formUploadLimit reads the upload limit of a hosted repository, such as 500MiB; empty is the format's default.
func formUploadLimit(
	r *http.Request,
) (int64, error) {
	v := strings.TrimSpace(r.PostFormValue("max_upload"))
	if v == "" {
		return 0, nil
	}
	size, err := bytesize.Parse(v)
	if err != nil {
		return 0, admin.Invalid("maximum upload size %q: %v", v, err)
	}
	return size, nil
}

// repositoriesOf is the list of the repositories of the organization of r.
func repositoriesOf(
	r *http.Request,
) string {
	return orgBase(org(r).Slug) + "repositories"
}

func (a *Admin) createStarterSet(
	w http.ResponseWriter,
	r *http.Request,
) {
	last, err := a.rules.CreateStarterSet(r.Context(), org(r).ID, r.PostFormValue("format"), r.PostFormValue("blob_store"))
	// The last repository created is the group, or the proxy of a format without group.
	done := "starter"
	if err == nil && last.Type == meta.Proxy {
		done = "pair"
	}
	a.answer(w, r, err, repositoriesOf(r), done, "admin-repository-new", a.loadNewRepository)
}

type repositoryData struct {
	repositoryRow
	// URL is the address clients use.
	URL        string
	Members    []string
	Candidates []string
	// Groups are those the repository belongs to, which it leaves when deleted.
	Groups   []string
	Age      ageField
	NotFound ageField
	// Outages are the last of a proxy's remote, the one that lasts first.
	Outages     []meta.Outage
	Permissions []auth.UserPermission
	// Levels are the permissions that may be granted.
	Levels []auth.Permission
	// Users are the members a permission may be granted to: administrators may do anything already.
	Users []string
	// UploadLimit is the size an upload to a hosted repository may reach, its own limit or the default.
	UploadLimit int64
	// Signs is true for a repository that signs its indexes, with SigningKeys, the current one first, replaced by
	// a key of KeyFields.
	Signs       bool
	SigningKeys []meta.SigningKey
	KeyFields   keyFields
}

// shownOutages is how many outages of a proxy's remote its page lists.
const shownOutages = 10

// CleanupDays returns the cleanup set through the API as an int64, the type the count template function takes.
func (d repositoryData) CleanupDays() int64 {
	return int64(d.CleanupUnusedDays)
}

// loadRepository reads the repository named in the path, with its members, groups, permissions and the users
// a permission may be granted to.
func (a *Admin) loadRepository(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	name, o := r.PathValue("name"), org(r)
	repo, err := a.ui.db.RepositoryByName(ctx, o.ID, name)
	if err != nil {
		return nil, err
	}
	data := repositoryData{
		repositoryRow: repositoryRow{Repository: repo},
		URL:           core.BaseURL(r) + core.Address(o.Slug, name),
		Age:           newAgeField(repo.MetadataMaxAge),
		NotFound:      newAgeField(repo.NotFoundCache),
		Levels:        auth.Permissions,
		UploadLimit:   a.rules.UploadLimit(repo),
	}
	if repo.Type == meta.Proxy {
		if data.Outages, err = a.ui.db.Outages(ctx, repo.ID, shownOutages); err != nil {
			return nil, err
		}
	}
	if repo.Type == meta.Group {
		members, err := a.ui.db.GroupMembers(ctx, repo.ID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			data.Members = append(data.Members, m.Name)
		}
		if data.Candidates, err = a.rules.Candidates(ctx, repo); err != nil {
			return nil, err
		}
	} else {
		store, err := a.ui.db.BlobStore(ctx, repo.BlobStoreID)
		if err != nil {
			return nil, err
		}
		data.BlobStore = store.Name
		usage, err := a.ui.db.RepositoryUsage(ctx, []int64{repo.ID})
		if err != nil {
			return nil, err
		}
		u := usage[repo.ID]
		data.Usage = &u
	}
	if data.Groups, err = a.ui.db.GroupsOf(ctx, repo.ID); err != nil {
		return nil, err
	}
	if data.Signs = a.rules.Signs(repo); data.Signs {
		data.KeyFields = keyFields{Algorithms: a.rules.SigningAlgorithms(repo.Format)}
		var keys map[int64][]meta.SigningKey
		if keys, err = a.ui.db.SigningFingerprints(ctx, []int64{repo.ID}); err != nil {
			return nil, err
		}
		data.SigningKeys = keys[repo.ID]
	}
	if data.Permissions, err = a.rules.Permissions(ctx, o.ID, name); err != nil {
		return nil, err
	}
	members, err := a.rules.Members(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if m.Role != meta.OrgAdmin {
			data.Users = append(data.Users, m.Username)
		}
	}
	return data, nil
}

func (a *Admin) repository(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-repository", a.loadRepository, "")
}

func (a *Admin) updateRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	name, o := r.PathValue("name"), org(r)
	repo, err := a.ui.db.RepositoryByName(r.Context(), o.ID, name)
	if err != nil {
		a.ui.fail(w, r, err)
		return
	}
	// No cleanup is sent, which waits for a fuller policy: the rules keep the one set through the API.
	settings := admin.RepositorySettings{
		Type:          string(repo.Type),
		RemoteURL:     strings.TrimSpace(r.PostFormValue("remote_url")),
		AnonymousRead: r.PostFormValue("anonymous_read") == "on",
	}
	switch repo.Type {
	case meta.Proxy:
		settings.RemoteAuth = formRemoteAuth(r)
		settings.RemoteCertificate = formCertificate(r)
		if settings.MetadataMaxAge, err = formAge(r); err == nil {
			settings.NotFoundCache, err = formNotFoundCache(r)
		}
	case meta.Hosted:
		// Only a form that shows the field changes the limit; one without it keeps the limit set.
		if r.PostForm.Has("max_upload") {
			var limit int64
			limit, err = formUploadLimit(r)
			settings.MaxUploadBytes = &limit
		}
	}
	if err == nil {
		_, err = a.rules.UpdateRepository(r.Context(), o.ID, name, settings)
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+name, "saved", "admin-repository", a.loadRepository)
}

func (a *Admin) setMembers(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	_, err := a.rules.SetMembers(r.Context(), org(r).ID, name, formList(r, "members"))
	a.answer(w, r, err, repositoriesOf(r)+"/"+name, "members", "admin-repository", a.loadRepository)
}

func (a *Admin) replaceSigningKey(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	change := formSigningKey(r)
	var err error
	if days := strings.TrimSpace(r.PostFormValue("transition_days")); days != "" {
		if change.TransitionDays, err = strconv.Atoi(days); err != nil {
			err = admin.Invalid("transition %q is not a number of days", days)
		}
	}
	if err == nil {
		_, err = a.rules.ReplaceSigningKey(r.Context(), org(r).ID, name, change)
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+name, "signing", "admin-repository", a.loadRepository)
}

func (a *Admin) setPermission(
	w http.ResponseWriter,
	r *http.Request,
) {
	name, user, orgID := r.PathValue("name"), r.PostFormValue("username"), org(r).ID
	var err error
	if perm := r.PostFormValue("permission"); perm == "none" {
		err = a.rules.Revoke(r.Context(), orgID, name, user)
	} else {
		err = a.rules.Grant(r.Context(), orgID, name, user, auth.Permission(perm))
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+name, "permission", "admin-repository", a.loadRepository)
}

func (a *Admin) deleteRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteRepository(r.Context(), org(r).ID, r.PathValue("name"))
	a.answer(w, r, err, repositoriesOf(r), "deleted", "admin-repository", a.loadRepository)
}
