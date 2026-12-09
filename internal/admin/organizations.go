// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// Organization returns the organization called slug.
func (a *Admin) Organization(
	ctx context.Context,
	slug string,
) (meta.Organization, error) {
	return a.db.OrganizationBySlug(ctx, slug)
}

// CreateOrganization checks the slug and the name, then creates the organization under the one called parent,
// or as a root when parent is empty.
func (a *Admin) CreateOrganization(
	ctx context.Context,
	slug string,
	name string,
	parent string,
) (meta.Organization, error) {
	if !ValidName(slug) {
		return meta.Organization{}, Invalid("slug %q must match %s", slug, NamePattern)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return meta.Organization{}, Invalid("name is required")
	}
	o := meta.Organization{Slug: slug, Name: name}
	if parent != "" {
		p, err := a.db.OrganizationBySlug(ctx, parent)
		if err != nil {
			return meta.Organization{}, err
		}
		o.ParentID = p.ID
	}
	return a.db.CreateOrganization(ctx, o)
}

// DeleteOrganization removes the organization called slug with its memberships and tokens; it is refused
// while it has sub-organizations or repositories.
func (a *Admin) DeleteOrganization(
	ctx context.Context,
	slug string,
) error {
	o, err := a.db.OrganizationBySlug(ctx, slug)
	if err != nil {
		return err
	}
	err = a.db.DeleteOrganization(ctx, o.ID)
	if errors.Is(err, meta.ErrConflict) {
		return fmt.Errorf("%w: organization %s still has sub-organizations or repositories: delete them first", meta.ErrConflict, slug)
	}
	return err
}

// SetMember makes the user called username a member of the organization orgID with role, or changes their role.
func (a *Admin) SetMember(
	ctx context.Context,
	orgID int64,
	username string,
	role meta.Role,
) error {
	if role != meta.OrgAdmin && role != meta.OrgMember {
		return Invalid("role must be %s or %s", meta.OrgAdmin, meta.OrgMember)
	}
	user, err := a.auth.UserByName(ctx, username)
	if err != nil {
		return err
	}
	return a.db.SetMembership(ctx, user.UserID, orgID, role)
}

// RemoveMember takes the member called username out of the organization orgID, with their permissions on its
// repositories and the tokens they issued for it.
func (a *Admin) RemoveMember(
	ctx context.Context,
	orgID int64,
	username string,
) error {
	user, err := a.member(ctx, orgID, username)
	if err != nil {
		return err
	}
	return a.db.RemoveMembership(ctx, user.UserID, orgID)
}

// Members lists the members of the organization orgID by username.
func (a *Admin) Members(
	ctx context.Context,
	orgID int64,
) ([]meta.Member, error) {
	return a.db.Members(ctx, orgID)
}

// GrantBlobStore lets the organization called org, and those below it, use the platform's blob store store.
func (a *Admin) GrantBlobStore(
	ctx context.Context,
	store string,
	org string,
) error {
	s, o, err := a.grantSubjects(ctx, store, org)
	if err != nil {
		return err
	}
	return a.db.GrantBlobStore(ctx, s.ID, o.ID)
}

// RevokeBlobStore withdraws a grant; the repositories already in the blob store keep it.
func (a *Admin) RevokeBlobStore(
	ctx context.Context,
	store string,
	org string,
) error {
	s, o, err := a.grantSubjects(ctx, store, org)
	if err != nil {
		return err
	}
	return a.db.RevokeBlobStore(ctx, s.ID, o.ID)
}

func (a *Admin) grantSubjects(
	ctx context.Context,
	store string,
	org string,
) (meta.BlobStore, meta.Organization, error) {
	s, err := a.db.BlobStoreByName(ctx, store)
	if err != nil {
		return meta.BlobStore{}, meta.Organization{}, err
	}
	o, err := a.db.OrganizationBySlug(ctx, org)
	if err != nil {
		return meta.BlobStore{}, meta.Organization{}, err
	}
	return s, o, nil
}

// UsableBlobStores lists the blob stores the organization orgID may put repositories in.
func (a *Admin) UsableBlobStores(
	ctx context.Context,
	orgID int64,
) ([]meta.BlobStore, error) {
	return a.db.UsableBlobStores(ctx, orgID)
}
