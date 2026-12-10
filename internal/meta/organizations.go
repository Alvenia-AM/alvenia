// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/seal"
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
const OrganizationColumns = `o.id, o.slug, coalesce(o.parent_id, 0),
	coalesce((SELECT p.slug FROM organizations p WHERE p.id = o.parent_id), ''), o.kek_id, o.key_wrapped, o.dek, o.name_sealed`

// CollectOrganization reads OrganizationColumns, first in the row, and opens the name with keys.
func CollectOrganization(
	keys *seal.Keyring,
	row pgx.CollectableRow,
	more ...any,
) (Organization, error) {
	var o Organization
	var s sealedOrganization
	if err := row.Scan(append([]any{&o.ID, &o.Slug, &o.ParentID, &o.Parent, &s.kekID, &s.keyWrapped, &s.dek, &s.name}, more...)...); err != nil {
		return Organization{}, err
	}
	var err error
	o.Name, err = s.openName(keys, o.ID)
	return o, err
}

func (db *DB) collectOrganization(
	row pgx.CollectableRow,
) (Organization, error) {
	return CollectOrganization(db.keys, row)
}

// CreateOrganization records an organization under its parent, or as a root when ParentID is zero, with a key of
// its own.
func (db *DB) CreateOrganization(
	ctx context.Context,
	o Organization,
) (Organization, error) {
	id, err := nextID(ctx, db.pool, orgsTable)
	if err != nil {
		return Organization{}, err
	}
	s, _, err := sealOrganization(db.keys, id, o.Name)
	if err != nil {
		return Organization{}, err
	}
	o.ID = id
	err = db.pool.QueryRow(ctx, `INSERT INTO organizations (id, slug, parent_id, kek_id, key_wrapped, dek, name_sealed)
		OVERRIDING SYSTEM VALUE VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING coalesce((SELECT slug FROM organizations WHERE id = $3), '')`,
		id, o.Slug, nullable(o.ParentID), s.kekID, s.keyWrapped, s.dek, s.name).Scan(&o.Parent)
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
	o, err := pgx.CollectExactlyOneRow(rows, db.collectOrganization)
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
	orgs, err := pgx.CollectRows(rows, db.collectOrganization)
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
	rows, err := db.pool.Query(ctx, `SELECT `+UserNameColumns+`, m.role FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list members of organization %d: %w", orgID, err)
	}
	members, err := pgx.CollectRows(rows, db.collectMember)
	if err != nil {
		return nil, fmt.Errorf("list members of organization %d: %w", orgID, err)
	}
	// Names are sealed: they are sorted once opened.
	slices.SortFunc(members, func(a, b Member) int {
		return strings.Compare(a.Username, b.Username)
	})
	return members, nil
}

func (db *DB) collectMember(
	row pgx.CollectableRow,
) (Member, error) {
	var m Member
	var name SealedUserName
	if err := row.Scan(append(name.Targets(), &m.Role)...); err != nil {
		return Member{}, err
	}
	var err error
	m.UserID = name.ID
	m.Username, err = name.Open(db.keys)
	return m, err
}

// MemberByName returns the member of the organization orgID called username, or ErrNotFound.
func (db *DB) MemberByName(
	ctx context.Context,
	orgID int64,
	username string,
) (Member, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+UserNameColumns+`, m.role FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1 AND u.username_index = ANY($2)`, orgID, UsernameIndexes(db.keys, username))
	// The name stays out of the errors, which reach the logs.
	if err != nil {
		return Member{}, fmt.Errorf("read a member of organization %d: %w", orgID, err)
	}
	m, err := pgx.CollectExactlyOneRow(rows, db.collectMember)
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, fmt.Errorf("member of organization %d: %w", orgID, ErrNotFound)
	}
	if err != nil {
		return Member{}, fmt.Errorf("read a member of organization %d: %w", orgID, err)
	}
	return m, nil
}

// Administrators names the administrators of each organization, by organization ID and username; one of an
// organization above is not listed.
func (db *DB) Administrators(
	ctx context.Context,
) (map[int64][]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT m.organization_id, `+UserNameColumns+` FROM memberships m
		JOIN users u ON u.id = m.user_id WHERE m.role = 'admin'`)
	if err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	admins := map[int64][]string{}
	var orgID int64
	var sealed SealedUserName
	_, err = pgx.ForEachRow(rows, append([]any{&orgID}, sealed.Targets()...), func() error {
		name, err := sealed.Open(db.keys)
		if err != nil {
			return err
		}
		admins[orgID] = append(admins[orgID], name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list administrators: %w", err)
	}
	for _, names := range admins {
		slices.Sort(names)
	}
	return admins, nil
}

// usableBlobStores selects by name, for the organization $1, the blob stores its repositories may use: its own
// and those an organization above shares with it (blob_store_usable_by). Of two with one name, the nearest serves
// and the other is not listed.
const usableBlobStores = `SELECT DISTINCT ON (b.name) ` + blobStoreColumns + `
	FROM ` + blobStoresTable + ` JOIN organizations_above($1) owner ON owner.id = b.organization_id
	WHERE blob_store_usable_by(b.id, $1) ORDER BY b.name, owner.depth`

// UsableBlobStores lists by name the blob stores the organization's repositories may use (usableBlobStores).
func (db *DB) UsableBlobStores(
	ctx context.Context,
	orgID int64,
) ([]BlobStore, error) {
	rows, err := db.pool.Query(ctx, usableBlobStores, orgID)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	stores, err := pgx.CollectRows(rows, db.collectBlobStore)
	if err != nil {
		return nil, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	return stores, nil
}

// UsableBlobStoresPage lists the page w of the blob stores the organization may use whose name contains name,
// whatever its case: names are lowercase by rule.
func (db *DB) UsableBlobStoresPage(
	ctx context.Context,
	orgID int64,
	name string,
	w Window,
) (Page[BlobStore], error) {
	matching := ` FROM (` + usableBlobStores + `) u WHERE strpos(u.name, lower($2)) > 0`
	var total int
	if err := db.pool.QueryRow(ctx, `SELECT count(*)`+matching, orgID, name).Scan(&total); err != nil {
		return Page[BlobStore]{}, fmt.Errorf("count blob stores of organization %d: %w", orgID, err)
	}
	w = w.Fit(total)
	rows, err := db.pool.Query(ctx, `SELECT u.*`+matching+` ORDER BY u.name LIMIT $3 OFFSET $4`, orgID, name, w.Size, w.Offset())
	if err != nil {
		return Page[BlobStore]{}, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	stores, err := pgx.CollectRows(rows, db.collectBlobStore)
	if err != nil {
		return Page[BlobStore]{}, fmt.Errorf("list blob stores of organization %d: %w", orgID, err)
	}
	return Page[BlobStore]{Rows: stores, Window: w, Total: total}, nil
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
	orgs, err := pgx.CollectRows(rows, db.collectOrganization)
	if err != nil {
		return nil, fmt.Errorf("list organizations below %d: %w", orgID, err)
	}
	return orgs, nil
}
