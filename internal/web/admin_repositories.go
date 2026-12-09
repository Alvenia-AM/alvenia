// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// repositoryRow is a repository as the lists show it; Usage is nil for a group, which holds nothing.
type repositoryRow struct {
	meta.Repository
	BlobStore string
	Usage     *meta.Usage
}

type repositoriesData struct {
	Rows    []repositoryRow
	Total   int
	Query   string
	Type    string
	Format  string
	Formats []string
}

// rows describes every repository with the name of its blob store and what it holds.
func (a *Admin) rows(
	r *http.Request,
) ([]repositoryRow, error) {
	ctx := r.Context()
	repos, err := a.ui.db.Repositories(ctx, org(r).ID)
	if err != nil {
		return nil, err
	}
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

// loadRepositories lists the repositories that match the search, type and format of the link.
func (a *Admin) loadRepositories(
	r *http.Request,
) (any, error) {
	all, err := a.rows(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	data := repositoriesData{
		Total:   len(all),
		Query:   strings.TrimSpace(q.Get("q")),
		Type:    q.Get("type"),
		Format:  q.Get("format"),
		Formats: a.formats,
	}
	// Names are lowercase by rule, so the search is too.
	query := strings.ToLower(data.Query)
	for _, row := range all {
		named := strings.Contains(row.Name, query)
		typed := data.Type == "" || string(row.Type) == data.Type
		formatted := data.Format == "" || row.Format == data.Format
		if named && typed && formatted {
			data.Rows = append(data.Rows, row)
		}
	}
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
	t := meta.RepositoryType(r.FormValue("type"))
	if slices.ContainsFunc(repositoryTypes, func(info typeInfo) bool {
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
	return data, nil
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
	var err error
	switch meta.RepositoryType(spec.Type) {
	case meta.Group:
		spec.Members = formList(r, "members")
	case meta.Proxy:
		spec.RemoteURL = strings.TrimSpace(r.PostFormValue("remote_url"))
		spec.MetadataMaxAge, err = formAge(r)
		fallthrough
	default:
		spec.BlobStore = r.PostFormValue("blob_store")
	}
	if err == nil {
		_, err = a.rules.CreateRepository(r.Context(), spec)
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+spec.Name+"?done=created", "admin-repository-new", a.loadNewRepository)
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
	_, err := a.rules.CreateStarterSet(r.Context(), org(r).ID, r.PostFormValue("format"), r.PostFormValue("blob_store"))
	a.answer(w, r, err, repositoriesOf(r)+"?done=starter", "admin-repository-new", a.loadNewRepository)
}

type repositoryData struct {
	repositoryRow
	// URL is the address clients use.
	URL        string
	Members    []string
	Candidates []string
	// Groups are those the repository belongs to, which it leaves when deleted.
	Groups      []string
	Age         ageField
	Permissions []auth.UserPermission
	// Levels are the permissions that may be granted.
	Levels []auth.Permission
	// Users are the members a permission may be granted to: administrators may do anything already.
	Users []string
}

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
		URL:           baseURL(r) + core.Address(o.Slug, name),
		Age:           newAgeField(repo.MetadataMaxAge),
		Levels:        auth.Permissions,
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
	if repo.Type == meta.Proxy {
		settings.MetadataMaxAge, err = formAge(r)
	}
	if err == nil {
		_, err = a.rules.UpdateRepository(r.Context(), o.ID, name, settings)
	}
	a.answer(w, r, err, repositoriesOf(r)+"/"+name+"?done=saved", "admin-repository", a.loadRepository)
}

func (a *Admin) setMembers(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	_, err := a.rules.SetMembers(r.Context(), org(r).ID, name, formList(r, "members"))
	a.answer(w, r, err, repositoriesOf(r)+"/"+name+"?done=members", "admin-repository", a.loadRepository)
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
	a.answer(w, r, err, repositoriesOf(r)+"/"+name+"?done=permission", "admin-repository", a.loadRepository)
}

func (a *Admin) deleteRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteRepository(r.Context(), org(r).ID, r.PathValue("name"))
	a.answer(w, r, err, repositoriesOf(r)+"?done=deleted", "admin-repository", a.loadRepository)
}
