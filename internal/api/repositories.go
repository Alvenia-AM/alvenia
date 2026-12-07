// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

type repositoryView struct {
	Name                  string   `json:"name"`
	Format                string   `json:"format"`
	Type                  string   `json:"type"`
	BlobStore             string   `json:"blob_store,omitempty"`
	RemoteURL             string   `json:"remote_url,omitempty"`
	MetadataMaxAgeSeconds int      `json:"metadata_max_age_seconds"`
	AnonymousRead         bool     `json:"anonymous_read"`
	CleanupUnusedDays     int      `json:"cleanup_unused_days,omitempty"`
	Members               []string `json:"members,omitempty"`
	URL                   string   `json:"url"`
}

// view describes repo, with the names of its blob store and of its members.
func (a *API) view(
	ctx context.Context,
	repo meta.Repository,
	storeNames map[int64]string,
) (repositoryView, error) {
	v := repositoryView{
		Name:                  repo.Name,
		Format:                repo.Format,
		Type:                  string(repo.Type),
		BlobStore:             storeNames[repo.BlobStoreID],
		RemoteURL:             repo.RemoteURL,
		MetadataMaxAgeSeconds: int(repo.MetadataMaxAge / time.Second),
		AnonymousRead:         repo.AnonymousRead,
		CleanupUnusedDays:     repo.CleanupUnusedDays,
		URL:                   core.RoutePrefix + repo.Name + "/",
	}
	if repo.Type != meta.Group {
		return v, nil
	}
	members, err := a.db.GroupMembers(ctx, repo.ID)
	if err != nil {
		return repositoryView{}, err
	}
	v.Members = make([]string, len(members))
	for i, m := range members {
		v.Members[i] = m.Name
	}
	return v, nil
}

func (a *API) storeNames(
	ctx context.Context,
) (map[int64]string, error) {
	stores, err := a.db.BlobStores(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(stores))
	for _, s := range stores {
		names[s.ID] = s.Name
	}
	return names, nil
}

func (a *API) listRepositories(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	repos, err := a.db.Repositories(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	names, err := a.storeNames(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	views := make([]repositoryView, 0, len(repos))
	for _, repo := range repos {
		v, err := a.view(ctx, repo, names)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		views = append(views, v)
	}
	a.reply(w, http.StatusOK, views)
}

func (a *API) getRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.replyRepository(w, r, http.StatusOK, r.PathValue("name"))
}

func (a *API) replyRepository(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	name string,
) {
	ctx := r.Context()
	repo, err := a.db.RepositoryByName(ctx, name)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	names, err := a.storeNames(ctx)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v, err := a.view(ctx, repo, names)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, status, v)
}

type createRepositoryRequest struct {
	Name                  string   `json:"name"`
	Format                string   `json:"format"`
	Type                  string   `json:"type"`
	BlobStore             string   `json:"blob_store"`
	RemoteURL             string   `json:"remote_url"`
	MetadataMaxAgeSeconds *int     `json:"metadata_max_age_seconds"`
	AnonymousRead         bool     `json:"anonymous_read"`
	CleanupUnusedDays     int      `json:"cleanup_unused_days"`
	Members               []string `json:"members"`
}

func (a *API) createRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req createRepositoryRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	spec := admin.RepositorySpec{
		Name:              req.Name,
		Format:            req.Format,
		Type:              req.Type,
		BlobStore:         req.BlobStore,
		RemoteURL:         req.RemoteURL,
		AnonymousRead:     req.AnonymousRead,
		CleanupUnusedDays: req.CleanupUnusedDays,
		Members:           req.Members,
	}
	if req.MetadataMaxAgeSeconds != nil {
		age := time.Duration(*req.MetadataMaxAgeSeconds) * time.Second
		spec.MetadataMaxAge = &age
	}
	created, err := a.admin.CreateRepository(r.Context(), spec)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.replyRepository(w, r, http.StatusCreated, created.Name)
}

type membersRequest struct {
	Members []string `json:"members"`
}

func (a *API) setMembers(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req membersRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	group, err := a.admin.SetMembers(r.Context(), r.PathValue("name"), req.Members)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.replyRepository(w, r, http.StatusOK, group.Name)
}

func (a *API) deleteRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	repo, err := a.db.RepositoryByName(ctx, r.PathValue("name"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.db.DeleteRepository(ctx, repo.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type permissionRequest struct {
	Permission auth.Permission `json:"permission"`
}

func (a *API) grant(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req permissionRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.admin.Grant(r.Context(), r.PathValue("name"), r.PathValue("username"), req.Permission); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) revoke(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := a.admin.Revoke(r.Context(), r.PathValue("name"), r.PathValue("username")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
