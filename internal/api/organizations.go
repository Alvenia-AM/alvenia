// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"fmt"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// administered returns the organization called slug when the caller administers it; any other, existing or not,
// is not found, so an organization learns nothing of the others.
func (a *API) administered(
	ctx context.Context,
	slug string,
) (meta.Organization, error) {
	o, err := a.admin.Organization(ctx, slug)
	if err != nil {
		return meta.Organization{}, err
	}
	ok, err := a.auth.Administers(ctx, principal(ctx), o.ID)
	if err != nil {
		return meta.Organization{}, err
	}
	if !ok {
		return meta.Organization{}, fmt.Errorf("organization %s: %w", slug, meta.ErrNotFound)
	}
	return o, nil
}

// membersOf resolves the organization whose members the caller manages; one they may not manage is not found.
func (a *API) membersOf(
	ctx context.Context,
	slug string,
) (meta.Organization, error) {
	o, err := a.admin.Organization(ctx, slug)
	if err != nil {
		return meta.Organization{}, err
	}
	ok, err := a.auth.ManagesMembers(ctx, principal(ctx), o.ID)
	if err != nil {
		return meta.Organization{}, err
	}
	if !ok {
		return meta.Organization{}, fmt.Errorf("organization %s: %w", slug, meta.ErrNotFound)
	}
	return o, nil
}

// mayManage checks that the caller may create or delete an organization under parentID: the platform
// administrator for a root, an administrator of the parent otherwise. A parent they do not administer is not
// found.
func (a *API) mayManage(
	ctx context.Context,
	parentID int64,
	parent string,
) error {
	p := principal(ctx)
	if parentID == 0 {
		if !p.PlatformAdmin {
			return fmt.Errorf("only the platform administrator creates or deletes a root organization: %w", core.ErrForbidden)
		}
		return nil
	}
	ok, err := a.auth.Administers(ctx, p, parentID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("organization %s: %w", parent, meta.ErrNotFound)
	}
	return nil
}

// newOrganization describes o, its parent named among slugs, by id.
func newOrganization(
	o meta.Organization,
	slugs map[int64]string,
) Organization {
	v := Organization{Slug: o.Slug, Name: o.Name}
	if parent, ok := slugs[o.ParentID]; ok {
		v.Parent = &parent
	}
	return v
}

// slugs reads the slug of every organization, by id.
func (a *API) slugs(
	ctx context.Context,
) (map[int64]string, error) {
	orgs, err := a.db.Organizations(ctx)
	if err != nil {
		return nil, err
	}
	slugs := make(map[int64]string, len(orgs))
	for _, o := range orgs {
		slugs[o.ID] = o.Slug
	}
	return slugs, nil
}

func (a *API) ListOrganizations(
	ctx context.Context,
	_ ListOrganizationsRequestObject,
) (ListOrganizationsResponseObject, error) {
	slugs, err := a.slugs(ctx)
	if err != nil {
		return nil, err
	}
	var orgs []meta.Organization
	if p := principal(ctx); p.PlatformAdmin && p.OrganizationID == 0 {
		if orgs, err = a.db.Organizations(ctx); err != nil {
			return nil, err
		}
	} else {
		seen, err := a.auth.Organizations(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, o := range seen {
			orgs = append(orgs, o.Organization)
		}
	}
	views := make(ListOrganizations200JSONResponse, 0, len(orgs))
	for _, o := range orgs {
		views = append(views, newOrganization(o, slugs))
	}
	return views, nil
}

func (a *API) CreateOrganization(
	ctx context.Context,
	req CreateOrganizationRequestObject,
) (CreateOrganizationResponseObject, error) {
	parent := ""
	var parentID int64
	if req.Body.Parent != nil {
		parent = *req.Body.Parent
		p, err := a.admin.Organization(ctx, parent)
		if err != nil {
			return nil, err
		}
		parentID = p.ID
	}
	if err := a.mayManage(ctx, parentID, parent); err != nil {
		return nil, err
	}
	o, err := a.admin.CreateOrganization(ctx, req.Body.Slug, req.Body.Name, parent)
	if err != nil {
		return nil, err
	}
	v := Organization{Slug: o.Slug, Name: o.Name}
	if parent != "" {
		v.Parent = &parent
	}
	return CreateOrganization201JSONResponse(v), nil
}

func (a *API) GetOrganization(
	ctx context.Context,
	req GetOrganizationRequestObject,
) (GetOrganizationResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	slugs, err := a.slugs(ctx)
	if err != nil {
		return nil, err
	}
	return GetOrganization200JSONResponse(newOrganization(o, slugs)), nil
}

func (a *API) DeleteOrganization(
	ctx context.Context,
	req DeleteOrganizationRequestObject,
) (DeleteOrganizationResponseObject, error) {
	o, err := a.admin.Organization(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	// A root is deleted by the platform administrator, a sub-organization by an administrator above it: an
	// administrator of the organization alone may not remove it.
	if err := a.mayManage(ctx, o.ParentID, req.Org); err != nil {
		return nil, err
	}
	if err := a.admin.DeleteOrganization(ctx, req.Org); err != nil {
		return nil, err
	}
	return DeleteOrganization204Response{}, nil
}

func (a *API) ListMembers(
	ctx context.Context,
	req ListMembersRequestObject,
) (ListMembersResponseObject, error) {
	o, err := a.membersOf(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	members, err := a.admin.Members(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	views := make(ListMembers200JSONResponse, 0, len(members))
	for _, m := range members {
		views = append(views, Member{Username: m.Username, Role: Role(m.Role)})
	}
	return views, nil
}

func (a *API) SetMember(
	ctx context.Context,
	req SetMemberRequestObject,
) (SetMemberResponseObject, error) {
	o, err := a.membersOf(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.SetMember(ctx, o.ID, req.Username, meta.Role(req.Body.Role)); err != nil {
		return nil, err
	}
	return SetMember204Response{}, nil
}

func (a *API) RemoveMember(
	ctx context.Context,
	req RemoveMemberRequestObject,
) (RemoveMemberResponseObject, error) {
	o, err := a.membersOf(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.RemoveMember(ctx, o.ID, req.Username); err != nil {
		return nil, err
	}
	return RemoveMember204Response{}, nil
}

func (a *API) ListUsableBlobStores(
	ctx context.Context,
	req ListUsableBlobStoresRequestObject,
) (ListUsableBlobStoresResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	stores, err := a.admin.UsableBlobStores(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	names := make(ListUsableBlobStores200JSONResponse, 0, len(stores))
	for _, s := range stores {
		names = append(names, s.Name)
	}
	return names, nil
}

func (a *API) GrantBlobStore(
	ctx context.Context,
	req GrantBlobStoreRequestObject,
) (GrantBlobStoreResponseObject, error) {
	if err := a.admin.GrantBlobStore(ctx, req.Name, req.Org); err != nil {
		return nil, err
	}
	return GrantBlobStore204Response{}, nil
}

func (a *API) RevokeBlobStore(
	ctx context.Context,
	req RevokeBlobStoreRequestObject,
) (RevokeBlobStoreResponseObject, error) {
	if err := a.admin.RevokeBlobStore(ctx, req.Name, req.Org); err != nil {
		return nil, err
	}
	return RevokeBlobStore204Response{}, nil
}
