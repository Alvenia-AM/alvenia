// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// storeNames reads the name of every blob store, by ID.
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

// view describes repo, with the name of its blob store among stores, what it holds among usage, for a group its
// members, for a hosted repository the upload limit that applies, and the keys it signs with.
func view(
	repo meta.Repository,
	stores map[int64]string,
	usage map[int64]meta.Usage,
	members []string,
	uploadLimit int64,
	keys []meta.SigningKey,
) Repository {
	v := Repository{
		Name:          repo.Name,
		Format:        Format(repo.Format),
		Type:          RepositoryType(repo.Type),
		AnonymousRead: repo.AnonymousRead,
		Url:           core.Address(repo.Organization, repo.Name),
	}
	if repo.Type == meta.Proxy {
		age, notFound := int(repo.MetadataMaxAge/time.Second), int(repo.NotFoundCache/time.Second)
		v.MetadataMaxAgeSeconds, v.NotFoundCacheSeconds = &age, &notFound
		if repo.RemoteAuth != "" {
			auth := RepositoryRemoteAuthType(repo.RemoteAuth)
			v.RemoteAuthType = &auth
		}
		if c := repo.RemoteCertificate; c != nil {
			v.RemoteCertificate = &RemoteCertificateInfo{Subject: c.Subject, NotAfter: c.NotAfter, Fingerprint: c.Fingerprint}
		}
	}
	if name, ok := stores[repo.BlobStoreID]; ok {
		v.BlobStore = &name
	}
	if repo.RemoteURL != "" {
		v.RemoteUrl = &repo.RemoteURL
	}
	if repo.CleanupUnusedDays != 0 {
		v.CleanupUnusedDays = &repo.CleanupUnusedDays
	}
	if repo.MaxUploadBytes != 0 {
		v.MaxUploadBytes = &repo.MaxUploadBytes
	}
	if repo.Type == meta.Hosted {
		v.UploadLimitBytes = &uploadLimit
	}
	if repo.Type == meta.Group {
		// Non-nil, so an empty group is encoded as [] and not null.
		names := append([]Name{}, members...)
		v.Members = &names
	} else {
		u := usage[repo.ID]
		v.Usage = &RepositoryUsage{AssetCount: u.Count, Size: u.Bytes}
	}
	if len(keys) > 0 {
		signing := signingKeys(keys)
		v.SigningKeys = &signing
	}
	return v
}

// signingKeys describes keys a repository signs with, never their private part.
func signingKeys(
	keys []meta.SigningKey,
) []SigningKey {
	out := make([]SigningKey, len(keys))
	for i, k := range keys {
		out[i] = SigningKey{Fingerprint: k.Fingerprint, RetiresAt: k.RetiresAt}
	}
	return out
}

func (a *API) ListRepositories(
	ctx context.Context,
	req ListRepositoriesRequestObject,
) (ListRepositoriesResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	repos, err := a.db.Repositories(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	members, err := a.db.GroupMemberNames(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	stores, err := a.storeNames(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(repos))
	for _, repo := range repos {
		ids = append(ids, repo.ID)
	}
	usage, err := a.db.RepositoryUsage(ctx, ids)
	if err != nil {
		return nil, err
	}
	keys, err := a.db.SigningFingerprints(ctx, ids)
	if err != nil {
		return nil, err
	}
	views := make(ListRepositories200JSONResponse, 0, len(repos))
	for _, repo := range repos {
		views = append(views, view(repo, stores, usage, members[repo.ID], a.admin.UploadLimit(repo), keys[repo.ID]))
	}
	return views, nil
}

func (a *API) GetRepository(
	ctx context.Context,
	req GetRepositoryRequestObject,
) (GetRepositoryResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	v, err := a.repository(ctx, o.ID, req.Name)
	if err != nil {
		return nil, err
	}
	return GetRepository200JSONResponse(v), nil
}

// repository describes the repository called name of the organization orgID.
func (a *API) repository(
	ctx context.Context,
	orgID int64,
	name string,
) (Repository, error) {
	repo, err := a.db.RepositoryByName(ctx, orgID, name)
	if err != nil {
		return Repository{}, err
	}
	var members []string
	if repo.Type == meta.Group {
		group, err := a.db.GroupMembers(ctx, repo.ID)
		if err != nil {
			return Repository{}, err
		}
		for _, m := range group {
			members = append(members, m.Name)
		}
	}
	stores, err := a.storeNames(ctx)
	if err != nil {
		return Repository{}, err
	}
	usage, err := a.db.RepositoryUsage(ctx, []int64{repo.ID})
	if err != nil {
		return Repository{}, err
	}
	keys, err := a.db.SigningFingerprints(ctx, []int64{repo.ID})
	if err != nil {
		return Repository{}, err
	}
	return view(repo, stores, usage, members, a.admin.UploadLimit(repo), keys[repo.ID]), nil
}

func (a *API) CreateRepository(
	ctx context.Context,
	req CreateRepositoryRequestObject,
) (CreateRepositoryResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	spec, err := repositorySpec(*req.Body)
	if err != nil {
		return nil, err
	}
	spec.OrganizationID = o.ID
	created, err := a.admin.CreateRepository(ctx, spec)
	if err != nil {
		return nil, err
	}
	v, err := a.repository(ctx, o.ID, created.Name)
	if err != nil {
		return nil, err
	}
	return CreateRepository201JSONResponse(v), nil
}

// repositorySpec reads the repository to create from the generated variant its type selects.
func repositorySpec(
	body RepositoryCreate,
) (admin.RepositorySpec, error) {
	v, err := body.ValueByDiscriminator()
	if err != nil {
		return admin.RepositorySpec{}, admin.Invalid("refusal.request", "Detail", err.Error())
	}
	switch r := v.(type) {
	case HostedRepositoryCreate:
		return admin.RepositorySpec{
			Name:              r.Name,
			Format:            string(r.Format),
			Type:              string(r.Type),
			BlobStore:         r.BlobStore,
			AnonymousRead:     value(r.AnonymousRead),
			CleanupUnusedDays: value(r.CleanupUnusedDays),
			MaxUploadBytes:    value(r.MaxUploadBytes),
			SigningKey:        value(r.SigningKey),
			SigningAlgorithm:  string(value(r.SigningAlgorithm)),
		}, nil
	case ProxyRepositoryCreate:
		spec := admin.RepositorySpec{
			Name:              r.Name,
			Format:            string(r.Format),
			Type:              string(r.Type),
			BlobStore:         r.BlobStore,
			RemoteURL:         r.RemoteUrl,
			AnonymousRead:     value(r.AnonymousRead),
			CleanupUnusedDays: value(r.CleanupUnusedDays),
			RemoteAuth:        remoteAuth(r.RemoteAuth),
			RemoteCertificate: remoteCertificate(r.RemoteCertificate),
		}
		var err error
		if spec.NotFoundCache, err = notFoundCache(r.NotFoundCacheSeconds); err != nil {
			return admin.RepositorySpec{}, err
		}
		if r.MetadataMaxAgeSeconds != nil {
			age, err := admin.MetadataMaxAge(*r.MetadataMaxAgeSeconds, time.Second)
			if err != nil {
				return admin.RepositorySpec{}, err
			}
			spec.MetadataMaxAge = &age
		}
		return spec, nil
	case GroupRepositoryCreate:
		return admin.RepositorySpec{
			Name:             r.Name,
			Format:           string(r.Format),
			Type:             string(r.Type),
			AnonymousRead:    value(r.AnonymousRead),
			Members:          r.Members,
			SigningKey:       value(r.SigningKey),
			SigningAlgorithm: string(value(r.SigningAlgorithm)),
		}, nil
	default:
		return admin.RepositorySpec{}, admin.Invalid("refusal.repository.type")
	}
}

func (a *API) UpdateRepository(
	ctx context.Context,
	req UpdateRepositoryRequestObject,
) (UpdateRepositoryResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	settings, err := repositorySettings(*req.Body)
	if err != nil {
		return nil, err
	}
	if _, err := a.admin.UpdateRepository(ctx, o.ID, req.Name, settings); err != nil {
		return nil, err
	}
	v, err := a.repository(ctx, o.ID, req.Name)
	if err != nil {
		return nil, err
	}
	return UpdateRepository200JSONResponse(v), nil
}

// repositorySettings reads the new settings from the generated variant the type selects.
func repositorySettings(
	body RepositoryUpdate,
) (admin.RepositorySettings, error) {
	v, err := body.ValueByDiscriminator()
	if err != nil {
		return admin.RepositorySettings{}, admin.Invalid("refusal.request", "Detail", err.Error())
	}
	switch r := v.(type) {
	// A PUT replaces every setting: a cleanup left out is none, not the stored one.
	case HostedRepositoryUpdate:
		days, limit := value(r.CleanupUnusedDays), value(r.MaxUploadBytes)
		return admin.RepositorySettings{
			Type:              string(r.Type),
			AnonymousRead:     value(r.AnonymousRead),
			CleanupUnusedDays: &days,
			MaxUploadBytes:    &limit,
		}, nil
	case ProxyRepositoryUpdate:
		days := value(r.CleanupUnusedDays)
		settings := admin.RepositorySettings{
			Type:              string(r.Type),
			RemoteURL:         r.RemoteUrl,
			AnonymousRead:     value(r.AnonymousRead),
			CleanupUnusedDays: &days,
			RemoteAuth:        remoteAuth(r.RemoteAuth),
			RemoteCertificate: remoteCertificate(r.RemoteCertificate),
		}
		var err error
		if settings.NotFoundCache, err = notFoundCache(r.NotFoundCacheSeconds); err != nil {
			return admin.RepositorySettings{}, err
		}
		if r.MetadataMaxAgeSeconds != nil {
			age, err := admin.MetadataMaxAge(*r.MetadataMaxAgeSeconds, time.Second)
			if err != nil {
				return admin.RepositorySettings{}, err
			}
			settings.MetadataMaxAge = &age
		}
		return settings, nil
	case GroupRepositoryUpdate:
		return admin.RepositorySettings{
			Type:          string(r.Type),
			AnonymousRead: value(r.AnonymousRead),
		}, nil
	default:
		return admin.RepositorySettings{}, admin.Invalid("refusal.repository.type")
	}
}

// notFoundCache reads the not-found cache a request may leave out, nil then for the default.
func notFoundCache(
	n *int,
) (*time.Duration, error) {
	if n == nil {
		return nil, nil
	}
	d, err := admin.NotFoundCache(*n, time.Second)
	return &d, err
}

func remoteAuth(
	r *RemoteAuth,
) *meta.RemoteCredentials {
	if r == nil {
		return nil
	}
	return &meta.RemoteCredentials{Type: string(r.Type), Username: value(r.Username), Password: value(r.Password), Token: value(r.Token)}
}

func remoteCertificate(
	r *RemoteCertificate,
) *admin.CertificateChange {
	if r == nil {
		return nil
	}
	return &admin.CertificateChange{Chain: value(r.Certificate), PrivateKey: value(r.PrivateKey), Remove: value(r.Remove)}
}

// maxOutages is how many outages of a remote the API lists.
const maxOutages = 100

func (a *API) ListOutages(
	ctx context.Context,
	req ListOutagesRequestObject,
) (ListOutagesResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	repo, err := a.db.RepositoryByName(ctx, o.ID, req.Name)
	if err != nil {
		return nil, err
	}
	outages, err := a.db.Outages(ctx, repo.ID, maxOutages)
	if err != nil {
		return nil, err
	}
	list := make(ListOutages200JSONResponse, len(outages))
	for i, out := range outages {
		list[i] = Outage{StartedAt: out.StartedAt, EndedAt: out.EndedAt, Failures: out.Failures, LastError: out.LastError, RetryAt: out.RetryAt}
	}
	return list, nil
}

func (a *API) ListPermissions(
	ctx context.Context,
	req ListPermissionsRequestObject,
) (ListPermissionsResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	perms, err := a.admin.Permissions(ctx, o.ID, req.Name)
	if err != nil {
		return nil, err
	}
	views := make(ListPermissions200JSONResponse, len(perms))
	for i, p := range perms {
		views[i] = UserPermission{Username: p.Username, Permission: Permission(p.Permission)}
	}
	return views, nil
}

func (a *API) GetPermission(
	ctx context.Context,
	req GetPermissionRequestObject,
) (GetPermissionResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := a.admin.Permission(ctx, o.ID, req.Name, req.Username)
	if err != nil {
		return nil, err
	}
	return GetPermission200JSONResponse{Username: req.Username, Permission: Permission(p)}, nil
}

// value is what p points to, the zero value when the optional field was left out.
func value[T any](
	p *T,
) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func (a *API) SetGroupMembers(
	ctx context.Context,
	req SetGroupMembersRequestObject,
) (SetGroupMembersResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	group, err := a.admin.SetMembers(ctx, o.ID, req.Name, req.Body.Members)
	if err != nil {
		return nil, err
	}
	v, err := a.repository(ctx, o.ID, group.Name)
	if err != nil {
		return nil, err
	}
	return SetGroupMembers200JSONResponse(v), nil
}

func (a *API) AddSigningKey(
	ctx context.Context,
	req AddSigningKeyRequestObject,
) (AddSigningKeyResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	keys, err := a.admin.ReplaceSigningKey(ctx, o.ID, req.Name, admin.SigningKeyChange{
		Key:            value(req.Body.SigningKey),
		Algorithm:      string(value(req.Body.SigningAlgorithm)),
		TransitionDays: value(req.Body.TransitionDays),
	})
	if err != nil {
		return nil, err
	}
	return AddSigningKey201JSONResponse(signingKeys(keys)), nil
}

func (a *API) DeleteRepository(
	ctx context.Context,
	req DeleteRepositoryRequestObject,
) (DeleteRepositoryResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.DeleteRepository(ctx, o.ID, req.Name); err != nil {
		return nil, err
	}
	return DeleteRepository204Response{}, nil
}

func (a *API) GrantPermission(
	ctx context.Context,
	req GrantPermissionRequestObject,
) (GrantPermissionResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.Grant(ctx, o.ID, req.Name, req.Username, auth.Permission(req.Body.Permission)); err != nil {
		return nil, err
	}
	return GrantPermission204Response{}, nil
}

func (a *API) RevokePermission(
	ctx context.Context,
	req RevokePermissionRequestObject,
) (RevokePermissionResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.Revoke(ctx, o.ID, req.Name, req.Username); err != nil {
		return nil, err
	}
	return RevokePermission204Response{}, nil
}
