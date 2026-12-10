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

// UsableBlobStores lists by name the blob stores the organization's repositories may use: its own and those an
// organization above shares with it (blob_store_usable_by). Of two with one name, the nearest serves and the other
// is not listed.
func (db *DB) UsableBlobStores(
	ctx context.Context,
	orgID int64,
) ([]BlobStore, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT ON (b.name) `+blobStoreColumns+`
		FROM blob_stores b JOIN organizations_above($1) owner ON owner.id = b.organization_id
		WHERE blob_store_usable_by(b.id, $1) ORDER BY b.name, owner.depth`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	stores, err := pgx.CollectRows(rows, collectBlobStore)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	return stores, nil
}

// SetBlobStoreSharing records which organizations below its owner the blob store serves; the selected ones are
// kept for SharingSelected only.
func (db *DB) SetBlobStoreSharing(
	ctx context.Context,
	storeID int64,
	sharing Sharing,
	orgIDs []int64,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE blob_stores SET sharing = $2 WHERE id = $1`, storeID, sharing)
		if err != nil {
			return fmt.Errorf("share blob store %d: %w", storeID, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("blob store %d: %w", storeID, ErrNotFound)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM blob_store_shares WHERE blob_store_id = $1`, storeID); err != nil {
			return fmt.Errorf("share blob store %d: %w", storeID, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO blob_store_shares (blob_store_id, organization_id) SELECT $1, unnest($2::bigint[])`,
			storeID, orgIDs); err != nil {
			return fmt.Errorf("share blob store %d: %w", storeID, Conflict(err))
		}
		return nil
	})
}

// BlobStoreShares names by slug the organizations the blob store is shared with when it is SharingSelected.
func (db *DB) BlobStoreShares(
	ctx context.Context,
	storeID int64,
) ([]string, error) {
	return db.names(ctx, `SELECT o.slug FROM blob_store_shares s JOIN organizations o ON o.id = s.organization_id
		WHERE s.blob_store_id = $1 ORDER BY o.slug`, storeID)
}

// StrandedRepositories lists the repositories that store in the blob store though their organization may no
// longer use it, its sharing having been withdrawn.
func (db *DB) StrandedRepositories(
	ctx context.Context,
	storeID int64,
) ([]Repository, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+` FROM repositories r
		WHERE r.blob_store_id = $1 AND NOT blob_store_usable_by($1, r.organization_id) ORDER BY `+repositorySlug+`, r.name`, storeID)
	if err != nil {
		return nil, fmt.Errorf("list the repositories left in blob store %d: %w", storeID, err)
	}
	repos, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return nil, fmt.Errorf("list the repositories left in blob store %d: %w", storeID, err)
	}
	return repos, nil
}

// OrganizationsBelow lists by slug every organization below orgID, not orgID itself.
func (db *DB) OrganizationsBelow(
	ctx context.Context,
	orgID int64,
) ([]Organization, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+OrganizationColumns+` FROM organizations o
		JOIN organizations_below($1) below ON below.id = o.id WHERE below.depth > 0 ORDER BY o.slug`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list organizations below %d: %w", orgID, err)
	}
	orgs, err := pgx.CollectRows(rows, collectOrganization)
	if err != nil {
		return nil, fmt.Errorf("list organizations below %d: %w", orgID, err)
	}
	return orgs, nil
}
