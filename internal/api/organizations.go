// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// organizationFor returns the organization called slug when check lets the caller in; any other, existing or
// not, is not found, so an organization learns nothing of the others.
func (a *API) organizationFor(
	ctx context.Context,
	slug string,
	check func(context.Context, auth.Principal, int64) (bool, error),
) (meta.Organization, error) {
	o, err := a.admin.Organization(ctx, slug)
	if err != nil {
		return meta.Organization{}, err
	}
	ok, err := check(ctx, principal(ctx), o.ID)
	if err != nil {
		return meta.Organization{}, err
	}
	if !ok {
		return meta.Organization{}, notFound(slug)
	}
	return o, nil
}

// administered resolves an organization the caller administers.
func (a *API) administered(
	ctx context.Context,
	slug string,
) (meta.Organization, error) {
	return a.organizationFor(ctx, slug, a.auth.Administers)
}

// membersOf resolves an organization whose members the caller manages.
func (a *API) membersOf(
	ctx context.Context,
	slug string,
) (meta.Organization, error) {
	return a.organizationFor(ctx, slug, a.auth.ManagesMembers)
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
		return notFound(parent)
	}
	return nil
}

// newOrganization describes o, with its parent for a sub-organization.
func newOrganization(
	o meta.Organization,
) Organization {
	v := Organization{Slug: o.Slug, Name: o.Name}
	if o.Parent != "" {
		v.Parent = &o.Parent
	}
	return v
}

func (a *API) ListOrganizations(
	ctx context.Context,
	_ ListOrganizationsRequestObject,
) (ListOrganizationsResponseObject, error) {
	var orgs []meta.Organization
	if p := principal(ctx); p.PlatformAdmin {
		var err error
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
		views = append(views, newOrganization(o))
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
	return CreateOrganization201JSONResponse(newOrganization(o)), nil
}

func (a *API) GetOrganization(
	ctx context.Context,
	req GetOrganizationRequestObject,
) (GetOrganizationResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	return GetOrganization200JSONResponse(newOrganization(o)), nil
}

func (a *API) DeleteOrganization(
	ctx context.Context,
	req DeleteOrganizationRequestObject,
) (DeleteOrganizationResponseObject, error) {
	o, err := a.admin.Organization(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	// A root is deleted by the platform administrator, a sub-organization by an administrator above it.
	if err := a.mayManage(ctx, o.ParentID, req.Org); err != nil {
		return nil, a.refuseDeletion(ctx, o, err)
	}
	if err := a.admin.DeleteOrganization(ctx, req.Org); err != nil {
		return nil, err
	}
	return DeleteOrganization204Response{}, nil
}

// refuseDeletion answers whoever may not delete o: refused when they administer o itself, and otherwise told
// it does not exist.
func (a *API) refuseDeletion(
	ctx context.Context,
	o meta.Organization,
	refusal error,
) error {
	if !errors.Is(refusal, core.ErrForbidden) && !errors.Is(refusal, meta.ErrNotFound) {
		return refusal
	}
	ok, err := a.auth.Administers(ctx, principal(ctx), o.ID)
	if err != nil {
		return err
	}
	if !ok {
		return notFound(o.Slug)
	}
	return fmt.Errorf("organization %s is deleted from above it: %w", o.Slug, core.ErrForbidden)
}

// notFound is the answer about an organization the caller does not see, whether or not it exists.
func notFound(
	slug string,
) error {
	return fmt.Errorf("organization %s: %w", slug, meta.ErrNotFound)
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
