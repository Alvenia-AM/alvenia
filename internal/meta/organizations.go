// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Role is what a member may do in an organization.
type Role string

const (
	// OrgAdmin administers the organization and every organization below it.
	OrgAdmin Role = "admin"
	// OrgMember sees the organization, and in it the repositories a permission opens to them.
	OrgMember Role = "member"
)

// DefaultOrganization is the slug of the organization an installation starts with, created by the migrations.
const DefaultOrganization = "default"

// Member is a user's membership of an organization.
type Member struct {
	UserID   int64
	Username string
	Role     Role
}

// OrganizationColumns are the columns of the organization o that CollectOrganization reads, its parent's slug with them.
const OrganizationColumns = `o.id, o.slug, o.name, coalesce(o.parent_id, 0),
	coalesce((SELECT p.slug FROM organizations p WHERE p.id = o.parent_id), '')`

// CollectOrganization reads OrganizationColumns, first in the row.
func CollectOrganization(
	row pgx.CollectableRow,
	more ...any,
) (Organization, error) {
	var o Organization
	err := row.Scan(append([]any{&o.ID, &o.Slug, &o.Name, &o.ParentID, &o.Parent}, more...)...)
	return o, err
}

func collectOrganization(
	row pgx.CollectableRow,
) (Organization, error) {
	return CollectOrganization(row)
}

// CreateOrganization records an organization under its parent, or as a root when ParentID is zero.
func (db *DB) CreateOrganization(
	ctx context.Context,
	o Organization,
) (Organization, error) {
	err := db.pool.QueryRow(ctx, `INSERT INTO organizations (slug, name, parent_id) VALUES ($1, $2, $3)
		RETURNING id, coalesce((SELECT slug FROM organizations WHERE id = $3), '')`,
		o.Slug, o.Name, nullable(o.ParentID)).Scan(&o.ID, &o.Parent)
	if err != nil {
		return Organization{}, fmt.Errorf("create organization %s: %w", o.Slug, Conflict(err))
	}
	return o, nil
}

// OrganizationBySlug returns the organization a repository address names, or ErrNotFound.
func (db *DB) OrganizationBySlug(
	ctx context.Context,
	slug string,
) (Organization, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+OrganizationColumns+` FROM organizations o WHERE o.slug = $1`, slug)
	if err != nil {
		return Organization{}, fmt.Errorf("read organization %s: %w", slug, err)
	}
	o, err := pgx.CollectExactlyOneRow(rows, collectOrganization)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, fmt.Errorf("organization %s: %w", slug, ErrNotFound)
	}
	if err != nil {
		return Organization{}, fmt.Errorf("read organization %s: %w", slug, err)
	}
	return o, nil
}

// Organizations lists every organization by slug.
func (db *DB) Organizations(
	ctx context.Context,
) ([]Organization, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+OrganizationColumns+` FROM organizations o ORDER BY o.slug`)
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	orgs, err := pgx.CollectRows(rows, collectOrganization)
	if err != nil {
		return nil, fmt.Errorf("list organizations: %w", err)
	}
	return orgs, nil
}

// DeleteOrganization removes an organization with its memberships and tokens; the schema refuses while it has
// sub-organizations or repositories.
func (db *DB) DeleteOrganization(
	ctx context.Context,
	id int64,
) error {
	tag, err := db.pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete organization %d: %w", id, Conflict(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("organization %d: %w", id, ErrNotFound)
	}
	return nil
}

// SetMembership makes the user a member of the organization with role, or changes their role.
func (db *DB) SetMembership(
	ctx context.Context,
	userID int64,
	orgID int64,
	role Role,
) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO memberships (user_id, organization_id, role) VALUES ($1, $2, $3)
		ON CONFLICT (user_id, organization_id) DO UPDATE SET role = excluded.role`, userID, orgID, role)
	if err != nil {
		return fmt.Errorf("set membership of user %d in organization %d: %w", userID, orgID, Conflict(err))
	}
	return nil
}

// RemoveMembership takes the user out of the organization, with their permissions on its repositories and the
// tokens they issued for it, in one transaction.
func (db *DB) RemoveMembership(
	ctx context.Context,
	userID int64,
	orgID int64,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM memberships WHERE user_id = $1 AND organization_id = $2`, userID, orgID)
		if err != nil {
			return fmt.Errorf("remove membership of user %d in organization %d: %w", userID, orgID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("membership of user %d in organization %d: %w", userID, orgID, ErrNotFound)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM repository_permissions p USING repositories r
			WHERE r.id = p.repository_id AND r.organization_id = $2 AND p.user_id = $1`, userID, orgID); err != nil {
			return fmt.Errorf("remove permissions of user %d in organization %d: %w", userID, orgID, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM tokens WHERE user_id = $1 AND organization_id = $2`, userID, orgID); err != nil {
			return fmt.Errorf("remove tokens of user %d in organization %d: %w", userID, orgID, err)
		}
		return nil
	})
}

// Members lists the members of the organization by username.
func (db *DB) Members(
	ctx context.Context,
	orgID int64,
) ([]Member, error) {
	rows, err := db.pool.Query(ctx, `SELECT u.id, u.username, m.role FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1 ORDER BY u.username`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list members of organization %d: %w", orgID, err)
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
		var m Member
		err := row.Scan(&m.UserID, &m.Username, &m.Role)
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("list members of organization %d: %w", orgID, err)
	}
	return members, nil
}

// MemberByName returns the member of the organization orgID called username, or ErrNotFound.
func (db *DB) MemberByName(
	ctx context.Context,
	orgID int64,
	username string,
) (Member, error) {
	var m Member
	err := db.pool.QueryRow(ctx, `SELECT u.id, u.username, m.role FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1 AND u.username = $2`, orgID, username).Scan(&m.UserID, &m.Username, &m.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, fmt.Errorf("user %s: %w", username, ErrNotFound)
	}
	if err != nil {
		return Member{}, fmt.Errorf("read member %s of organization %d: %w", username, orgID, err)
	}
	return m, nil
}

// Administrators names the administrators of each organization, by organization ID; one of an organization above
// is not listed.
func (db *DB) Administrators(
	ctx context.Context,
) (map[int64][]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT m.organization_id, u.username FROM memberships m
		JOIN users u ON u.id = m.user_id WHERE m.role = 'admin' ORDER BY u.username`)
	if err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	admins := map[int64][]string{}
	var orgID int64
	var name string
	_, err = pgx.ForEachRow(rows, []any{&orgID, &name}, func() error {
		admins[orgID] = append(admins[orgID], name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	return admins, nil
}

// ancestors is the organization $1 and every organization above it, each with its distance from $1.
const ancestors = `WITH RECURSIVE up AS (
		SELECT id, parent_id, 0 AS depth FROM organizations WHERE id = $1
		UNION SELECT o.id, o.parent_id, up.depth + 1 FROM organizations o JOIN up ON o.id = up.parent_id
	)`

// UsableBlobStores lists by name the blob stores the organization's repositories may use: its own and those of the
// organizations above it. Of two with one name, the nearest serves and the other is not listed.
func (db *DB) UsableBlobStores(
	ctx context.Context,
	orgID int64,
) ([]BlobStore, error) {
	rows, err := db.pool.Query(ctx, ancestors+` SELECT DISTINCT ON (b.name) `+blobStoreColumns+`
		FROM blob_stores b JOIN up ON up.id = b.organization_id ORDER BY b.name, up.depth`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	stores, err := pgx.CollectRows(rows, collectBlobStore)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	return stores, nil
}

// IsAncestor reports whether the organization ancestorID is orgID itself or one above it.
func (db *DB) IsAncestor(
	ctx context.Context,
	ancestorID int64,
	orgID int64,
) (bool, error) {
	var found bool
	err := db.pool.QueryRow(ctx, ancestors+` SELECT EXISTS (SELECT 1 FROM up WHERE id = $2)`, orgID, ancestorID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("read ancestors of organization %d: %w", orgID, err)
	}
	return found, nil
}
