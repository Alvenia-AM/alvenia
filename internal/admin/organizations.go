// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// MaxOrganizationName is the longest name, in characters, an organization may have.
const MaxOrganizationName = 200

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
		return meta.Organization{}, Invalid("refusal.organization.slug-pattern", "Slug", slug, "Pattern", NamePattern)
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxOrganizationName {
		return meta.Organization{}, Invalid("refusal.organization.name-length", "Max", MaxOrganizationName)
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
// while it has sub-organizations, repositories or blob stores.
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
		return i18n.NewError(meta.ErrConflict, "refusal.organization.not-empty", "Slug", slug)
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
		return Invalid("refusal.organization.role", "Admin", meta.OrgAdmin, "Member", meta.OrgMember)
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

// UsableBlobStores lists the blob stores the organization orgID may put repositories in: its own and, unless one of
// its own has the name, those of the organizations above it.
func (a *Admin) UsableBlobStores(
	ctx context.Context,
	orgID int64,
) ([]meta.BlobStore, error) {
	return a.db.UsableBlobStores(ctx, orgID)
}
