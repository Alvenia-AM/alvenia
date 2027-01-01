// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// Conflict marks a unique or foreign key violation of err with ErrConflict, and returns other errors as they are.
func Conflict(
	err error,
) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	switch pgErr.Code {
	case pgerrcode.UniqueViolation:
		return i18n.NewError(ErrConflict, "refusal.conflict.taken", "Detail", pgErr.Message)
	case pgerrcode.ForeignKeyViolation:
		return i18n.NewError(ErrConflict, "refusal.conflict.in-use", "Detail", pgErr.Message)
	}
	return err
}

// DB reads and writes the metadata; keys seal the values kept at rest.
type DB struct {
	pool *pgxpool.Pool
	keys *seal.Keyring
}

// New wraps a pool whose schema is migrated.
func New(
	pool *pgxpool.Pool,
	keys *seal.Keyring,
) *DB {
	return &DB{pool: pool, keys: keys}
}

// CreateBlobStore registers a storage backend of the organization s.OrganizationID.
func (db *DB) CreateBlobStore(
	ctx context.Context,
	s BlobStore,
) (BlobStore, error) {
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		orgKey, err := lockedOrgKey(ctx, tx, db.keys, s.OrganizationID)
		if err != nil {
			return err
		}
		if s.ID, err = nextID(ctx, tx, storesTable); err != nil {
			return err
		}
		dek, config, err := sealConfig(orgKey, s.ID, s.Config)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO blob_stores (id, organization_id, name, type, dek, config_sealed)
			OVERRIDING SYSTEM VALUE VALUES ($1, $2, $3, $4, $5, $6)
			RETURNING (SELECT slug FROM organizations WHERE id = $2), sharing`, s.ID, s.OrganizationID, s.Name, s.Type, dek, config).
			Scan(&s.Organization, &s.Sharing)
	})
	if err != nil {
		return BlobStore{}, fmt.Errorf("create blob store %s: %w", s.Name, Conflict(err))
	}
	return s, nil
}

// lockedOrgKey opens the key of the organization orgID and holds its row until tx ends: a renewal of the key,
// which locks that row too, cannot replace it under a DEK being wrapped in it.
func lockedOrgKey(
	ctx context.Context,
	tx pgx.Tx,
	keys *seal.Keyring,
	orgID int64,
) ([]byte, error) {
	var kekID int32
	var wrapped []byte
	err := tx.QueryRow(ctx, `SELECT `+orgKeyColumns+` FROM organizations o WHERE o.id = $1 FOR SHARE`, orgID).Scan(&kekID, &wrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("organization %d: %w", orgID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read the key of organization %d: %w", orgID, err)
	}
	return openOrgKey(keys, orgID, kekID, wrapped)
}

// blobStoresTable joins each blob store b to its owner bo, whose key opens it.
const blobStoresTable = `blob_stores b JOIN organizations bo ON bo.id = b.organization_id`

// blobStoreColumns are read by collectBlobStore, from blobStoresTable.
const blobStoreColumns = `b.id, b.organization_id, bo.slug, b.name, b.type, b.sharing, b.dek, b.config_sealed, bo.kek_id, bo.key_wrapped`

func (db *DB) collectBlobStore(
	row pgx.CollectableRow,
) (BlobStore, error) {
	var s BlobStore
	var dek, config, keyWrapped []byte
	var kekID int32
	if err := row.Scan(&s.ID, &s.OrganizationID, &s.Organization, &s.Name, &s.Type, &s.Sharing, &dek, &config, &kekID, &keyWrapped); err != nil {
		return BlobStore{}, err
	}
	orgKey, err := openOrgKey(db.keys, s.OrganizationID, kekID, keyWrapped)
	if err != nil {
		return BlobStore{}, err
	}
	key, err := openRowKey(storesTable, s.ID, orgKey, dek)
	if err != nil {
		return BlobStore{}, err
	}
	s.Config, err = key.open(configColumn, config)
	return s, err
}

// blobStore reads the one blob store the query selects, or ErrNotFound naming it what.
func (db *DB) blobStore(
	ctx context.Context,
	what string,
	where string,
	args ...any,
) (BlobStore, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+blobStoreColumns+` FROM `+blobStoresTable+` WHERE `+where, args...)
	if err != nil {
		return BlobStore{}, fmt.Errorf("read blob store %s: %w", what, err)
	}
	s, err := pgx.CollectExactlyOneRow(rows, db.collectBlobStore)
	if errors.Is(err, pgx.ErrNoRows) {
		return BlobStore{}, fmt.Errorf("blob store %s: %w", what, ErrNotFound)
	}
	if err != nil {
		return BlobStore{}, fmt.Errorf("read blob store %s: %w", what, err)
	}
	return s, nil
}

// BlobStore returns a storage backend by id.
func (db *DB) BlobStore(
	ctx context.Context,
	id int64,
) (BlobStore, error) {
	return db.blobStore(ctx, strconv.FormatInt(id, 10), `b.id = $1`, id)
}

// BlobStoreByName returns the storage backend named name that the organization orgID owns; one owned by another
// organization, even one above that shares it, is reported as ErrNotFound.
func (db *DB) BlobStoreByName(
	ctx context.Context,
	orgID int64,
	name string,
) (BlobStore, error) {
	return db.blobStore(ctx, name, `b.organization_id = $1 AND b.name = $2`, orgID, name)
}

// UpdateBlobStoreConfig replaces the configuration of a storage backend, sealed under a new DEK.
func (db *DB) UpdateBlobStoreConfig(
	ctx context.Context,
	id int64,
	config []byte,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The organization's row is locked first, as the renewal of its key does, then the blob store's by the
		// UPDATE: in that one order, the two cannot wait on each other.
		var orgID int64
		err := tx.QueryRow(ctx, `SELECT organization_id FROM blob_stores WHERE id = $1`, id).Scan(&orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("blob store %d: %w", id, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("read blob store %d: %w", id, err)
		}
		orgKey, err := lockedOrgKey(ctx, tx, db.keys, orgID)
		if err != nil {
			return fmt.Errorf("update blob store %d: %w", id, err)
		}
		dek, sealed, err := sealConfig(orgKey, id, config)
		if err != nil {
			return fmt.Errorf("update blob store %d: %w", id, err)
		}
		tag, err := tx.Exec(ctx, `UPDATE blob_stores SET dek = $2, config_sealed = $3 WHERE id = $1`, id, dek, sealed)
		if err != nil {
			return fmt.Errorf("update blob store %d: %w", id, err)
		}
		// Deleted since it was read.
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("blob store %d: %w", id, ErrNotFound)
		}
		return nil
	})
}

// DeleteBlobStore removes a storage backend; the schema refuses while a repository uses it or a blob is recorded in it.
func (db *DB) DeleteBlobStore(
	ctx context.Context,
	id int64,
) error {
	tag, err := db.pool.Exec(ctx, `DELETE FROM blob_stores WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete blob store %d: %w", id, Conflict(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("blob store %d: %w", id, ErrNotFound)
	}
	return nil
}

// BlobStores lists every storage backend of the instance, by id, for the worker's passes.
func (db *DB) BlobStores(
	ctx context.Context,
) ([]BlobStore, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+blobStoreColumns+` FROM `+blobStoresTable+` ORDER BY b.id`)
	if err != nil {
		return nil, fmt.Errorf("list blob stores: %w", err)
	}
	stores, err := pgx.CollectRows(rows, db.collectBlobStore)
	if err != nil {
		return nil, fmt.Errorf("list blob stores: %w", err)
	}
	return stores, nil
}

// repositorySlug reads the slug of the organization of the repository r.
const repositorySlug = `(SELECT slug FROM organizations WHERE id = r.organization_id)`

// qualifiedName reads the repository r as organization/repository, the form Repository.QualifiedName writes.
const qualifiedName = repositorySlug + ` || '/' || r.name`

const repositoryColumns = `r.id, r.organization_id, ` + repositorySlug + `, r.name, r.format, r.type, coalesce(r.blob_store_id, 0), coalesce(r.remote_url, ''), r.metadata_max_age_seconds, r.anonymous_read, coalesce(r.cleanup_unused_days, 0), coalesce(r.max_upload_bytes, 0), r.not_found_cache_seconds, coalesce((SELECT type FROM remote_credentials WHERE repository_id = r.id), ''), ` + certificateColumns

// scanRepository reads a row of repositoryColumns, then into extra the columns selected after them.
func scanRepository(
	row pgx.Row,
	extra ...any,
) (Repository, error) {
	var r Repository
	var maxAge, notFound int
	var cert certificateRow
	fields := []any{&r.ID, &r.OrganizationID, &r.Organization, &r.Name, &r.Format, &r.Type, &r.BlobStoreID, &r.RemoteURL, &maxAge, &r.AnonymousRead, &r.CleanupUnusedDays, &r.MaxUploadBytes, &notFound, &r.RemoteAuth,
		&cert.subject, &cert.notAfter, &cert.fingerprint}
	err := row.Scan(append(fields, extra...)...)
	r.MetadataMaxAge = time.Duration(maxAge) * time.Second
	r.NotFoundCache = time.Duration(notFound) * time.Second
	r.RemoteCertificate = cert.info()
	return r, err
}

func collectRepository(
	row pgx.CollectableRow,
) (Repository, error) {
	return scanRepository(row)
}

func nullable[T comparable](
	v T,
) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// CreateRepository registers a repository; the schema rejects a type inconsistent with its fields.
func (db *DB) CreateRepository(
	ctx context.Context,
	r Repository,
) (Repository, error) {
	err := db.pool.QueryRow(ctx, `INSERT INTO repositories (organization_id, name, format, type, blob_store_id, remote_url, metadata_max_age_seconds, anonymous_read, cleanup_unused_days, max_upload_bytes, not_found_cache_seconds)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id, (SELECT slug FROM organizations WHERE id = $1)`,
		r.OrganizationID, r.Name, r.Format, r.Type, nullable(r.BlobStoreID), nullable(r.RemoteURL), int(r.MetadataMaxAge/time.Second), r.AnonymousRead, nullable(r.CleanupUnusedDays),
		nullable(r.MaxUploadBytes), int(r.NotFoundCache/time.Second),
	).Scan(&r.ID, &r.Organization)
	if err != nil {
		return Repository{}, fmt.Errorf("create repository %s: %w", r.Name, Conflict(err))
	}
	return r, nil
}

// RepositoryByName returns the repository called name in the organization orgID, or ErrNotFound.
func (db *DB) RepositoryByName(
	ctx context.Context,
	orgID int64,
	name string,
) (Repository, error) {
	r, err := scanRepository(db.pool.QueryRow(ctx, `SELECT `+repositoryColumns+` FROM repositories r WHERE r.organization_id = $1 AND r.name = $2`, orgID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, fmt.Errorf("repository %s: %w", name, ErrNotFound)
	}
	if err != nil {
		return Repository{}, fmt.Errorf("read repository %s: %w", name, err)
	}
	return r, nil
}

// RepositoryAt returns the repository an address names, organization slug and repository name, in one query, or
// ErrNotFound when either is unknown.
func (db *DB) RepositoryAt(
	ctx context.Context,
	org string,
	name string,
) (Repository, error) {
	r, err := scanRepository(db.pool.QueryRow(ctx, `SELECT `+repositoryColumns+` FROM repositories r
		JOIN organizations o ON o.id = r.organization_id WHERE o.slug = $1 AND r.name = $2`, org, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, fmt.Errorf("repository %s/%s: %w", org, name, ErrNotFound)
	}
	if err != nil {
		return Repository{}, fmt.Errorf("read repository %s/%s: %w", org, name, err)
	}
	return r, nil
}

// TakenRepositoryNames returns, sorted, those of names a repository of the organization orgID already has.
func (db *DB) TakenRepositoryNames(
	ctx context.Context,
	orgID int64,
	names []string,
) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT name FROM repositories WHERE organization_id = $1 AND name = ANY($2) ORDER BY name`, orgID, names)
	if err != nil {
		return nil, fmt.Errorf("check repository names: %w", err)
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("check repository names: %w", err)
	}
	return taken, nil
}

// RepositoriesByID lists the repositories of the given ids, by organization slug then name.
func (db *DB) RepositoriesByID(
	ctx context.Context,
	ids []int64,
) ([]Repository, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+` FROM repositories r WHERE r.id = ANY($1) ORDER BY `+repositorySlug+`, r.name`, ids)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	repos, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	return repos, nil
}

// Repositories lists by name the repositories of the organization orgID.
func (db *DB) Repositories(
	ctx context.Context,
	orgID int64,
) ([]Repository, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+` FROM repositories r WHERE r.organization_id = $1 ORDER BY r.name`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	repos, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}
	return repos, nil
}

// RepositoryFilter narrows the repositories of an organization; an empty field keeps them all. Name matches
// any part of the name, whatever its case: names are lowercase by rule.
type RepositoryFilter struct {
	Name   string
	Type   string
	Format string
}

// RepositoriesPage lists by name the page w of the repositories of the organization orgID that match f.
func (db *DB) RepositoriesPage(
	ctx context.Context,
	orgID int64,
	f RepositoryFilter,
	w Window,
) (Page[Repository], error) {
	const matching = ` FROM repositories r WHERE r.organization_id = $1 AND strpos(r.name, lower($2)) > 0
		AND ($3 = '' OR r.type = $3) AND ($4 = '' OR r.format = $4)`
	args := []any{orgID, f.Name, f.Type, f.Format}
	var total int
	if err := db.pool.QueryRow(ctx, `SELECT count(*)`+matching, args...).Scan(&total); err != nil {
		return Page[Repository]{}, fmt.Errorf("count repositories: %w", err)
	}
	w = w.Fit(total)
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+matching+` ORDER BY r.name LIMIT $5 OFFSET $6`, append(args, w.Size, w.Offset())...)
	if err != nil {
		return Page[Repository]{}, fmt.Errorf("list repositories: %w", err)
	}
	repos, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return Page[Repository]{}, fmt.Errorf("list repositories: %w", err)
	}
	return Page[Repository]{Rows: repos, Window: w, Total: total}, nil
}

// DeleteRepository removes a repository with its components and assets, and takes it out of the groups it
// belongs to; its blobs wait for the orphan purge.
func (db *DB) DeleteRepository(
	ctx context.Context,
	id int64,
) error {
	tag, err := db.pool.Exec(ctx, `DELETE FROM repositories WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete repository %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repository %d: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateRepository replaces the settings that may change: remote, index max age, anonymous read, cleanup,
// upload limit and how long a proxy remembers a missing path.
func (db *DB) UpdateRepository(
	ctx context.Context,
	r Repository,
) error {
	tag, err := db.pool.Exec(ctx, `UPDATE repositories
		SET remote_url = $2, metadata_max_age_seconds = $3, anonymous_read = $4, cleanup_unused_days = $5, max_upload_bytes = $6,
			not_found_cache_seconds = $7 WHERE id = $1`,
		r.ID, nullable(r.RemoteURL), int(r.MetadataMaxAge/time.Second), r.AnonymousRead, nullable(r.CleanupUnusedDays), nullable(r.MaxUploadBytes),
		int(r.NotFoundCache/time.Second))
	if err != nil {
		return fmt.Errorf("update repository %d: %w", r.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("repository %d: %w", r.ID, ErrNotFound)
	}
	return nil
}

// SetGroupMembers replaces the members of a group, in resolution order.
func (db *DB) SetGroupMembers(
	ctx context.Context,
	groupID int64,
	memberIDs []int64,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM group_members WHERE group_id = $1`, groupID); err != nil {
			return fmt.Errorf("clear members of group %d: %w", groupID, err)
		}
		positions := make([]int, len(memberIDs))
		for i := range positions {
			positions[i] = i
		}
		_, err := tx.Exec(ctx, `INSERT INTO group_members (group_id, member_id, position)
			SELECT $1, m.id, m.position FROM unnest($2::bigint[], $3::int[]) AS m(id, position)`,
			groupID, memberIDs, positions)
		if err != nil {
			return fmt.Errorf("set members of group %d: %w", groupID, Conflict(err))
		}
		return nil
	})
}

// GroupMembers returns the members of a group in resolution order.
func (db *DB) GroupMembers(
	ctx context.Context,
	groupID int64,
) ([]Repository, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+`
		FROM group_members g JOIN repositories r ON r.id = g.member_id
		WHERE g.group_id = $1 ORDER BY g.position`, groupID)
	if err != nil {
		return nil, fmt.Errorf("read members of group %d: %w", groupID, err)
	}
	members, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return nil, fmt.Errorf("read members of group %d: %w", groupID, err)
	}
	return members, nil
}

// GroupTree returns, in one query, the members of the group groupID and of every group nested in it, by group
// and in order; a group listed in its own tree is read once, so a cycle ends.
func (db *DB) GroupTree(
	ctx context.Context,
	groupID int64,
) (map[int64][]Repository, error) {
	rows, err := db.pool.Query(ctx, `WITH RECURSIVE tree (id) AS (
			SELECT $1::bigint
			UNION
			SELECT g.member_id FROM group_members g JOIN tree t ON g.group_id = t.id
		)
		SELECT `+repositoryColumns+`, g.group_id
		FROM group_members g JOIN repositories r ON r.id = g.member_id
		WHERE g.group_id IN (SELECT id FROM tree) ORDER BY g.group_id, g.position`, groupID)
	if err != nil {
		return nil, fmt.Errorf("read the tree of group %d: %w", groupID, err)
	}
	defer rows.Close()
	tree := map[int64][]Repository{}
	for rows.Next() {
		var group int64
		member, err := scanRepository(rows, &group)
		if err != nil {
			return nil, fmt.Errorf("read the tree of group %d: %w", groupID, err)
		}
		tree[group] = append(tree[group], member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the tree of group %d: %w", groupID, err)
	}
	return tree, nil
}

// GroupsOf names the groups the repository memberID belongs to.
func (db *DB) GroupsOf(
	ctx context.Context,
	memberID int64,
) ([]string, error) {
	return db.names(ctx, `SELECT r.name FROM group_members g JOIN repositories r ON r.id = g.group_id
		WHERE g.member_id = $1 ORDER BY r.name`, memberID)
}

// RepositoriesIn lists the repositories storing their files in the blob store storeID, by organization then name.
func (db *DB) RepositoriesIn(
	ctx context.Context,
	storeID int64,
) ([]Repository, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+repositoryColumns+` FROM repositories r WHERE r.blob_store_id = $1
		ORDER BY `+repositorySlug+`, r.name`, storeID)
	if err != nil {
		return nil, fmt.Errorf("list repositories in blob store %d: %w", storeID, err)
	}
	repos, err := pgx.CollectRows(rows, collectRepository)
	if err != nil {
		return nil, fmt.Errorf("list repositories in blob store %d: %w", storeID, err)
	}
	return repos, nil
}

func (db *DB) names(
	ctx context.Context,
	query string,
	id int64,
) ([]string, error) {
	rows, err := db.pool.Query(ctx, query, id)
	if err != nil {
		return nil, fmt.Errorf("read names: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read names: %w", err)
	}
	return names, nil
}

// GroupMemberNames returns the member names of every group of the organization orgID, by group ID, in
// resolution order.
func (db *DB) GroupMemberNames(
	ctx context.Context,
	orgID int64,
) (map[int64][]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT g.group_id, r.name
		FROM group_members g JOIN repositories r ON r.id = g.member_id
		WHERE r.organization_id = $1
		ORDER BY g.group_id, g.position`, orgID)
	if err != nil {
		return nil, fmt.Errorf("read group members: %w", err)
	}
	members := map[int64][]string{}
	var groupID int64
	var name string
	_, err = pgx.ForEachRow(rows, []any{&groupID, &name}, func() error {
		members[groupID] = append(members[groupID], name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read group members: %w", err)
	}
	return members, nil
}

const assetColumns = `id, repository_id, coalesce(component_id, 0), path, blob_digest, size, content_type, created_at, verified_at,
	last_downloaded_at, attributes`

// scanAsset reads a row of assetColumns.
func scanAsset(
	row pgx.Row,
) (Asset, error) {
	var a Asset
	err := row.Scan(&a.ID, &a.RepositoryID, &a.ComponentID, &a.Path, &a.Digest, &a.Size, &a.ContentType, &a.CreatedAt, &a.VerifiedAt,
		&a.LastDownloadedAt, &a.Attributes)
	return a, err
}

// Asset returns the asset at path in a repository, or ErrNotFound.
func (db *DB) Asset(
	ctx context.Context,
	repositoryID int64,
	path string,
) (Asset, error) {
	a, err := scanAsset(db.pool.QueryRow(ctx, `SELECT `+assetColumns+` FROM assets WHERE repository_id = $1 AND path = $2`, repositoryID, path))
	if errors.Is(err, pgx.ErrNoRows) {
		return Asset{}, fmt.Errorf("asset %s: %w", path, ErrNotFound)
	}
	if err != nil {
		return Asset{}, fmt.Errorf("read asset %s: %w", path, err)
	}
	return a, nil
}

// AssetsUnder returns the assets of a repository whose path starts with prefix, by path.
func (db *DB) AssetsUnder(
	ctx context.Context,
	repositoryID int64,
	prefix string,
) ([]Asset, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+assetColumns+` FROM assets
		WHERE repository_id = $1 AND left(path, length($2)) = $2 ORDER BY path`, repositoryID, prefix)
	if err != nil {
		return nil, fmt.Errorf("list assets under %s: %w", prefix, err)
	}
	assets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Asset, error) {
		return scanAsset(row)
	})
	if err != nil {
		return nil, fmt.Errorf("list assets under %s: %w", prefix, err)
	}
	return assets, nil
}

// HeldPaths returns which of paths an asset holds in one of the repositories repositoryIDs.
func (db *DB) HeldPaths(
	ctx context.Context,
	repositoryIDs []int64,
	paths []string,
) (map[string]bool, error) {
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT path FROM assets WHERE repository_id = ANY($1) AND path = ANY($2)`, repositoryIDs, paths)
	if err != nil {
		return nil, fmt.Errorf("look up %d paths: %w", len(paths), err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the held paths: %w", err)
	}
	out := make(map[string]bool, len(held))
	for _, p := range held {
		out[p] = true
	}
	return out, nil
}

// IndexedAssetsUnder returns the assets of a repository under prefix that carry attributes, the entries of
// its format's index.
func (db *DB) IndexedAssetsUnder(
	ctx context.Context,
	repositoryID int64,
	prefix string,
) ([]Asset, error) {
	return db.indexedAssets(ctx, repositoryID, prefix, "")
}

// IndexedAssetsDirectlyUnder returns the indexed assets of a repository right under prefix, none of a
// sub-folder: the packages of a folder, its sub-folders being folders of their own.
func (db *DB) IndexedAssetsDirectlyUnder(
	ctx context.Context,
	repositoryID int64,
	prefix string,
) ([]Asset, error) {
	return db.indexedAssets(ctx, repositoryID, prefix, ` AND strpos(substr(path, length($2) + 1), '/') = 0`)
}

func (db *DB) indexedAssets(
	ctx context.Context,
	repositoryID int64,
	prefix string,
	condition string,
) ([]Asset, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+assetColumns+` FROM assets
		WHERE repository_id = $1 AND left(path, length($2)) = $2 AND attributes IS NOT NULL`+condition+` ORDER BY path`, repositoryID, prefix)
	if err != nil {
		return nil, fmt.Errorf("list indexed assets under %s: %w", prefix, err)
	}
	assets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Asset, error) {
		return scanAsset(row)
	})
	if err != nil {
		return nil, fmt.Errorf("list indexed assets under %s: %w", prefix, err)
	}
	return assets, nil
}

// IndexedState names the state of a repository's index under prefix: its entries' count, largest and summed IDs,
// and the latest time one was written, which a replacement in place moves.
func (db *DB) IndexedState(
	ctx context.Context,
	repositoryID int64,
	prefix string,
) (string, error) {
	var count, largest, sum, written int64
	err := db.pool.QueryRow(ctx, `SELECT count(*), coalesce(max(id), 0), coalesce(sum(id), 0),
			coalesce((extract(epoch FROM max(verified_at)) * 1000000)::bigint, 0) FROM assets
		WHERE repository_id = $1 AND left(path, length($2)) = $2 AND attributes IS NOT NULL`, repositoryID, prefix).
		Scan(&count, &largest, &sum, &written)
	if err != nil {
		return "", fmt.Errorf("read the state of the index under %s: %w", prefix, err)
	}
	return fmt.Sprintf("%d-%d-%d-%d", count, largest, sum, written), nil
}

// IndexedAssetsWith returns the assets of a repository under prefix whose attributes give key the value value,
// for a format whose paths do not single out what it looks for.
func (db *DB) IndexedAssetsWith(
	ctx context.Context,
	repositoryID int64,
	prefix string,
	key string,
	value string,
) ([]Asset, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+assetColumns+` FROM assets
		WHERE repository_id = $1 AND left(path, length($2)) = $2 AND attributes->>$3 = $4 ORDER BY path`, repositoryID, prefix, key, value)
	if err != nil {
		return nil, fmt.Errorf("list indexed assets under %s with %s: %w", prefix, key, err)
	}
	assets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Asset, error) {
		return scanAsset(row)
	})
	if err != nil {
		return nil, fmt.Errorf("list indexed assets under %s with %s: %w", prefix, key, err)
	}
	return assets, nil
}

// Component returns the package version an asset belongs to, or ErrNotFound.
func (db *DB) Component(
	ctx context.Context,
	id int64,
) (ComponentKey, error) {
	var c ComponentKey
	err := db.pool.QueryRow(ctx, `SELECT namespace, name, version FROM components WHERE id = $1`, id).Scan(&c.Namespace, &c.Name, &c.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ComponentKey{}, fmt.Errorf("component %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return ComponentKey{}, fmt.Errorf("read component %d: %w", id, err)
	}
	return c, nil
}

// Stats sums the assets of the given repositories; a blob shared by several assets of a blob store counts once in
// Stored, and an asset kept as a Xet file counts the xorbs it reads, each once.
func (db *DB) Stats(
	ctx context.Context,
	repositoryIDs []int64,
) (Stats, error) {
	var s Stats
	err := db.pool.QueryRow(ctx, `WITH held AS (
			SELECT r.blob_store_id, a.blob_digest, a.size FROM assets a JOIN repositories r ON r.id = a.repository_id
			WHERE a.repository_id = ANY($1)
		), stored AS (
			SELECT b.blob_store_id, b.digest, b.size FROM held h JOIN blobs b ON b.blob_store_id = h.blob_store_id AND b.digest = h.blob_digest
			UNION
			SELECT b.blob_store_id, b.digest, b.size FROM held h
				JOIN xet_files f ON f.blob_store_id = h.blob_store_id AND f.digest = h.blob_digest
				JOIN xet_file_xorbs fx ON fx.blob_store_id = f.blob_store_id AND fx.file_hash = f.hash
				JOIN xet_xorbs x ON x.blob_store_id = fx.blob_store_id AND x.hash = fx.xorb_hash
				JOIN blobs b ON b.blob_store_id = x.blob_store_id AND b.digest = x.blob_digest
		)
		SELECT count(*), coalesce(sum(size), 0), (SELECT coalesce(sum(size), 0) FROM stored)
		FROM held`, repositoryIDs).Scan(&s.Assets, &s.Bytes, &s.Stored)
	if err != nil {
		return Stats{}, fmt.Errorf("sum assets: %w", err)
	}
	return s, nil
}

// RepositoryUsage counts the assets of the given repositories and sums their size, by repository ID;
// a repository holding none is absent.
func (db *DB) RepositoryUsage(
	ctx context.Context,
	repositoryIDs []int64,
) (map[int64]Usage, error) {
	return db.usage(ctx, `SELECT repository_id, count(*), sum(size) FROM assets WHERE repository_id = ANY($1) GROUP BY repository_id`, repositoryIDs)
}

// BlobStoreUsage counts the blobs of the given blob stores and sums their size, by blob store ID;
// a blob store holding none is absent.
func (db *DB) BlobStoreUsage(
	ctx context.Context,
	blobStoreIDs []int64,
) (map[int64]Usage, error) {
	return db.usage(ctx, `SELECT blob_store_id, count(*), sum(size) FROM blobs WHERE blob_store_id = ANY($1) GROUP BY blob_store_id`, blobStoreIDs)
}

func (db *DB) usage(
	ctx context.Context,
	query string,
	ids []int64,
) (map[int64]Usage, error) {
	rows, err := db.pool.Query(ctx, query, ids)
	if err != nil {
		return nil, fmt.Errorf("sum usage: %w", err)
	}
	usage := map[int64]Usage{}
	var id int64
	var u Usage
	_, err = pgx.ForEachRow(rows, []any{&id, &u.Count, &u.Bytes}, func() error {
		usage[id] = u
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("sum usage: %w", err)
	}
	return usage, nil
}

// AssetInput is what SaveAsset records.
type AssetInput struct {
	Repository  Repository
	Path        string
	Blob        blob.Info
	ContentType string
	// Component is nil for an asset outside any component, such as a raw file or an index.
	Component *ComponentKey
	// Attributes is the JSON the format's index says of the asset, nil when it says nothing; it replaces what
	// the asset said before, as its content does.
	Attributes json.RawMessage
	// New refuses, with ErrConflict, a path that already holds an asset.
	New bool
}

// blobLockClass is the first key of the advisory locks on blobs, apart from every other lock of Alvenia.
const blobLockClass = 0x626c6f62 // "blob"

// blobLock is, in SQL, the key of the advisory lock on the blob of a store and a digest, given as SQL
// expressions. An upload holds it while it records the blob, and the purge while it deletes one.
func blobLock(
	store string,
	digest string,
) string {
	return fmt.Sprintf("%d, hashtext(%s::text || '/' || %s)", blobLockClass, store, digest)
}

// lockBlob takes, until the end of the transaction, the lock on the blob of store $1 and digest $2.
var lockBlob = `SELECT pg_advisory_xact_lock(` + blobLock("$1::bigint", "$2::text") + `)`

// orphanBlob is, in SQL, a blob b of store $1 that no asset, revision, xorb nor upload chunk references and that
// was not written within grace, $2 seconds.
const orphanBlob = `b.blob_store_id = $1 AND b.written_at < now() - make_interval(secs => $2)
	AND NOT EXISTS (SELECT 1 FROM assets a JOIN repositories r ON r.id = a.repository_id
		WHERE r.blob_store_id = b.blob_store_id AND a.blob_digest = b.digest)
	AND NOT EXISTS (SELECT 1 FROM revision_files rf JOIN revisions v ON v.id = rf.revision_id JOIN repositories r ON r.id = v.repository_id
		WHERE r.blob_store_id = b.blob_store_id AND rf.digest = b.digest)
	AND NOT EXISTS (SELECT 1 FROM xet_xorbs x WHERE x.blob_store_id = b.blob_store_id AND x.blob_digest = b.digest)
	AND NOT EXISTS (SELECT 1 FROM upload_chunks c WHERE c.blob_store_id = b.blob_store_id AND c.digest = b.digest)`

// ReserveBlob records a blob before its content is stored, so the orphan purge, which spares a blob written
// within its grace, leaves it alone until SaveAsset records its asset.
func (db *DB) ReserveBlob(
	ctx context.Context,
	storeID int64,
	info blob.Info,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockBlob, storeID, info.Digest); err != nil {
			return fmt.Errorf("lock blob %s: %w", info.Digest, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO blobs (blob_store_id, digest, size) VALUES ($1, $2, $3)
			ON CONFLICT (blob_store_id, digest) DO UPDATE SET written_at = now()`, storeID, info.Digest, info.Size); err != nil {
			return fmt.Errorf("reserve blob %s: %w", info.Digest, err)
		}
		return nil
	})
}

// holdBlob takes, in tx, the lock on a blob ReserveBlob recorded and renews it, for a record referencing it.
// It reports a blob the purge removed since, its content maybe deleted after it was stored: recorded again for
// the purge to reclaim, it must be referenced by nothing.
func holdBlob(
	ctx context.Context,
	tx pgx.Tx,
	storeID int64,
	info blob.Info,
) (bool, error) {
	if _, err := tx.Exec(ctx, lockBlob, storeID, info.Digest); err != nil {
		return false, fmt.Errorf("lock blob: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE blobs SET written_at = now() WHERE blob_store_id = $1 AND digest = $2`, storeID, info.Digest)
	if err != nil {
		return false, fmt.Errorf("record blob: %w", err)
	}
	if tag.RowsAffected() != 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO blobs (blob_store_id, digest, size) VALUES ($1, $2, $3)`, storeID, info.Digest, info.Size); err != nil {
		return true, fmt.Errorf("record blob: %w", err)
	}
	return true, nil
}

// SaveAsset records the asset of a blob ReserveBlob recorded before its content was stored, creating or
// replacing the asset at its path; a replaced asset's former blob stays in the store until the orphan purge.
// A blob the purge removed meanwhile, its content maybe deleted after it was stored, is recorded again for
// the purge to reclaim, and the asset is refused with ErrBlobPurged.
func (db *DB) SaveAsset(
	ctx context.Context,
	in AssetInput,
) (Asset, error) {
	var a Asset
	purged := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		if purged, err = holdBlob(ctx, tx, in.Repository.BlobStoreID, in.Blob); err != nil || purged {
			return err
		}
		var componentID *int64
		if c := in.Component; c != nil {
			var id int64
			err := tx.QueryRow(ctx, `INSERT INTO components (repository_id, namespace, name, version) VALUES ($1, $2, $3, $4)
				ON CONFLICT (repository_id, namespace, name, version) DO UPDATE SET name = EXCLUDED.name RETURNING id`,
				in.Repository.ID, c.Namespace, c.Name, c.Version).Scan(&id)
			if err != nil {
				return fmt.Errorf("record component: %w", err)
			}
			componentID = &id
		}
		onConflict := `DO UPDATE SET component_id = EXCLUDED.component_id, blob_digest = EXCLUDED.blob_digest,
				size = EXCLUDED.size, content_type = EXCLUDED.content_type, attributes = EXCLUDED.attributes, verified_at = now()`
		if in.New {
			onConflict = `DO NOTHING`
		}
		saved, err := scanAsset(tx.QueryRow(ctx, `INSERT INTO assets (repository_id, component_id, path, blob_digest, size, content_type, attributes)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (repository_id, path) `+onConflict+` RETURNING `+assetColumns,
			in.Repository.ID, componentID, in.Path, in.Blob.Digest, in.Blob.Size, in.ContentType, in.Attributes,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("asset %s exists: %w", in.Path, ErrConflict)
		}
		if err != nil {
			return err
		}
		a = saved
		return notifyAssetSaved(ctx, tx, AssetEvent{RepositoryID: in.Repository.ID, Repository: in.Repository.QualifiedName(), Path: in.Path, Size: in.Blob.Size})
	})
	if err == nil && purged {
		err = ErrBlobPurged
	}
	if err != nil {
		return Asset{}, fmt.Errorf("save asset %s: %w", in.Path, err)
	}
	return a, nil
}

// assetsChannel names, in SQL, the notification channel of saved assets: the schema completes it, so two
// installations sharing a database never hear each other. Its MD5 keeps the name at 47 bytes whatever the
// schema, under the 64 bytes pg_notify refuses. Both the sender and ListenAssets use it.
const assetsChannel = `'alvenia_assets.' || md5(current_schema())`

// ListenAssets makes conn listen to the saved assets of its schema; it must not serve other queries after.
func ListenAssets(
	ctx context.Context,
	conn *pgx.Conn,
) error {
	var channel string
	if err := conn.QueryRow(ctx, `SELECT `+assetsChannel).Scan(&channel); err != nil {
		return fmt.Errorf("name the assets channel: %w", err)
	}
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return fmt.Errorf("listen to %s: %w", channel, err)
	}
	return nil
}

// maxNotifyPayload stays under PostgreSQL's 8000-byte limit on a notification payload.
const maxNotifyPayload = 7900

// AssetEvent tells that an asset was saved; it travels as the JSON payload of a notification.
type AssetEvent struct {
	RepositoryID int64 `json:"repository_id"`
	// Repository is organization/repository, as the addresses write it.
	Repository string `json:"repository"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
}

func notifyAssetSaved(
	ctx context.Context,
	tx pgx.Tx,
	e AssetEvent,
) error {
	return notifyAssetsSaved(ctx, tx, []AssetEvent{e})
}

// notifyAssetsSaved queues the events with tx, so they are sent at commit only. An event too large for a
// notification, a path of several kilobytes, is dropped: a page misses one refresh, the upload succeeds.
func notifyAssetsSaved(
	ctx context.Context,
	tx pgx.Tx,
	events []AssetEvent,
) error {
	payloads := make([]string, 0, len(events))
	for _, e := range events {
		payload, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("encode the saved asset event: %w", err)
		}
		if len(payload) <= maxNotifyPayload {
			payloads = append(payloads, string(payload))
		}
	}
	if len(payloads) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify(`+assetsChannel+`, p) FROM unnest($1::text[]) p`, payloads); err != nil {
		return fmt.Errorf("notify the saved assets: %w", err)
	}
	return nil
}

// DeleteAsset removes the asset at path, and its component once it holds no other asset.
func (db *DB) DeleteAsset(
	ctx context.Context,
	repositoryID int64,
	path string,
) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var componentID *int64
		err := tx.QueryRow(ctx, `DELETE FROM assets WHERE repository_id = $1 AND path = $2 RETURNING component_id`, repositoryID, path).
			Scan(&componentID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("asset %s: %w", path, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("delete asset %s: %w", path, err)
		}
		if componentID == nil {
			return nil
		}
		_, err = tx.Exec(ctx, `DELETE FROM components c WHERE c.id = $1 AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.component_id = c.id)`, *componentID)
		if err != nil {
			return fmt.Errorf("delete empty component %d: %w", *componentID, err)
		}
		return nil
	})
}

// Entry is one name directly under a browsed folder: a sub-folder or an asset.
type Entry struct {
	Name string
	Dir  bool
	// Size is the size of the asset, zero for a folder.
	Size int64
	// First is when the asset, or the first asset under the folder, was stored.
	First time.Time
}

// Children lists what is directly under prefix ("" or a path ending in "/") in a repository,
// folders first, then by name.
func (db *DB) Children(
	ctx context.Context,
	repositoryID int64,
	prefix string,
) ([]Entry, error) {
	rows, err := db.pool.Query(ctx, `SELECT split_part(rest, '/', 1) AS name, strpos(rest, '/') > 0 AS dir,
			CASE WHEN strpos(rest, '/') > 0 THEN 0 ELSE max(size) END AS size, min(created_at) AS first
		FROM (SELECT substr(path, length($2) + 1) AS rest, size, created_at FROM assets
			WHERE repository_id = $1 AND left(path, length($2)) = $2) a
		GROUP BY 1, 2 ORDER BY 2 DESC, 1`, repositoryID, prefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", prefix, err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.Name, &e.Dir, &e.Size, &e.First)
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", prefix, err)
	}
	return entries, nil
}

// Hit is an asset found by a search.
type Hit struct {
	// Repository is organization/repository, as the addresses write it.
	Repository string
	Path       string
	Size       int64
	CreatedAt  time.Time
}

// SearchAssets finds up to limit assets whose path contains text, case ignored, among the given repositories.
func (db *DB) SearchAssets(
	ctx context.Context,
	text string,
	repositoryIDs []int64,
	limit int,
) ([]Hit, error) {
	pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text) + "%"
	rows, err := db.pool.Query(ctx, `SELECT `+qualifiedName+` AS repository, a.path, a.size, a.created_at FROM assets a
		JOIN repositories r ON r.id = a.repository_id
		WHERE a.repository_id = ANY($1) AND a.path ILIKE $2 ORDER BY a.path, repository LIMIT $3`, repositoryIDs, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("search %q: %w", text, err)
	}
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Hit, error) {
		var h Hit
		err := row.Scan(&h.Repository, &h.Path, &h.Size, &h.CreatedAt)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("search %q: %w", text, err)
	}
	return hits, nil
}

// RecentAssets returns the limit assets most recently added to the given repositories, newest first.
func (db *DB) RecentAssets(
	ctx context.Context,
	repositoryIDs []int64,
	limit int,
) ([]Hit, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+qualifiedName+`, a.path, a.size, a.created_at FROM assets a JOIN repositories r ON r.id = a.repository_id
		WHERE a.repository_id = ANY($1) ORDER BY a.created_at DESC, a.id DESC LIMIT $2`, repositoryIDs, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent assets: %w", err)
	}
	hits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Hit, error) {
		var h Hit
		err := row.Scan(&h.Repository, &h.Path, &h.Size, &h.CreatedAt)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("list recent assets: %w", err)
	}
	return hits, nil
}

// TouchDownload records that an asset was served, at most once an hour so a busy asset costs no write per download.
func (db *DB) TouchDownload(
	ctx context.Context,
	assetID int64,
) error {
	_, err := db.pool.Exec(ctx, `UPDATE assets SET last_downloaded_at = now()
		WHERE id = $1 AND (last_downloaded_at IS NULL OR last_downloaded_at < now() - interval '1 hour')`, assetID)
	if err != nil {
		return fmt.Errorf("record download of asset %d: %w", assetID, err)
	}
	return nil
}

// DeleteAssetsWithDigest removes the assets of a repository under prefix whose content is digest, and the
// components they leave empty, returning how many went: a manifest and every tag naming it, for one.
func (db *DB) DeleteAssetsWithDigest(
	ctx context.Context,
	repositoryID int64,
	prefix string,
	digest blob.Digest,
) (int64, error) {
	var deleted int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `DELETE FROM assets WHERE repository_id = $1 AND left(path, length($2)) = $2 AND blob_digest = $3
			RETURNING component_id`, repositoryID, prefix, string(digest))
		if err != nil {
			return fmt.Errorf("delete the assets of %s under %s: %w", digest, prefix, err)
		}
		components, err := pgx.CollectRows(rows, pgx.RowTo[*int64])
		if err != nil {
			return fmt.Errorf("delete the assets of %s under %s: %w", digest, prefix, err)
		}
		deleted = int64(len(components))
		_, err = tx.Exec(ctx, `DELETE FROM components c WHERE c.id = ANY($1) AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.component_id = c.id)`, components)
		if err != nil {
			return fmt.Errorf("delete empty components: %w", err)
		}
		return nil
	})
	return deleted, err
}

// DeleteUnusedAssets applies every repository's cleanup policy: it deletes the assets neither downloaded
// nor written for cleanup_unused_days, then the components left empty. It returns the assets deleted.
func (db *DB) DeleteUnusedAssets(
	ctx context.Context,
) (int64, error) {
	var deleted int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM assets a USING repositories r
			WHERE r.id = a.repository_id AND r.cleanup_unused_days IS NOT NULL
				AND greatest(a.last_downloaded_at, a.verified_at) < now() - make_interval(days => r.cleanup_unused_days)`)
		if err != nil {
			return fmt.Errorf("delete unused assets: %w", err)
		}
		deleted = tag.RowsAffected()
		_, err = tx.Exec(ctx, `DELETE FROM components c WHERE NOT EXISTS (SELECT 1 FROM assets a WHERE a.component_id = c.id)`)
		if err != nil {
			return fmt.Errorf("delete empty components: %w", err)
		}
		return nil
	})
	return deleted, err
}

// purgeBatch bounds the blobs one round of the purge locks at once, within PostgreSQL's lock table.
const purgeBatch = 500

// PurgeOrphanBlobs deletes the blobs of a store that nothing references and that were not written within
// grace: their content with del, then their record. It holds each blob's lock from the check that it is an
// orphan until its record is gone, so an upload of the same content, which takes the lock to reserve the blob
// and to record its asset, waits or stores it again afterwards, never pointing at deleted content. A blob an
// upload holds is skipped until the next pass. A failure of del stops the purge and keeps that blob recorded.
// The Xet files and xorbs nothing reads go first, so the blobs of those xorbs go in the same pass, and the
// uploads no commit named are forgotten.
func (db *DB) PurgeOrphanBlobs(
	ctx context.Context,
	storeID int64,
	grace time.Duration,
	del func(blob.Digest) error,
) (int, error) {
	if err := db.purgeOrphanXet(ctx, storeID, grace); err != nil {
		return 0, err
	}
	if err := db.forgetUploads(ctx, storeID, grace); err != nil {
		return 0, err
	}
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("acquire connection: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock_all()`)
		conn.Release()
	}()
	purged := 0
	after := ""
	for {
		candidates, locked, err := lockOrphanBlobs(ctx, conn, storeID, grace, after)
		if err != nil {
			return purged, err
		}
		n, err := purgeLocked(ctx, conn, storeID, grace, locked, del)
		purged += n
		if err != nil {
			return purged, err
		}
		if len(candidates) < purgeBatch {
			return purged, nil
		}
		after = string(candidates[len(candidates)-1])
	}
}

// lockOrphanBlobs takes, on conn, the locks it can of the next orphan blobs after the digest after, and
// returns those blobs and the ones it locked.
func lockOrphanBlobs(
	ctx context.Context,
	conn *pgxpool.Conn,
	storeID int64,
	grace time.Duration,
	after string,
) ([]blob.Digest, []string, error) {
	rows, err := conn.Query(ctx, `SELECT c.digest, pg_try_advisory_lock(`+blobLock("c.blob_store_id", "c.digest")+`)
		FROM (SELECT b.blob_store_id, b.digest FROM blobs b WHERE `+orphanBlob+` AND b.digest > $3
			ORDER BY b.digest LIMIT $4) c`, storeID, grace.Seconds(), after, purgeBatch)
	if err != nil {
		return nil, nil, fmt.Errorf("lock orphan blobs of store %d: %w", storeID, err)
	}
	var candidates []blob.Digest
	var locked []string
	var d blob.Digest
	var held bool
	_, err = pgx.ForEachRow(rows, []any{&d, &held}, func() error {
		candidates = append(candidates, d)
		if held {
			locked = append(locked, string(d))
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("lock orphan blobs of store %d: %w", storeID, err)
	}
	return candidates, locked, nil
}

// purgeLocked deletes the blobs among locked that are still orphans now their locks are held, then releases
// the locks of conn.
func purgeLocked(
	ctx context.Context,
	conn *pgxpool.Conn,
	storeID int64,
	grace time.Duration,
	locked []string,
	del func(blob.Digest) error,
) (int, error) {
	if len(locked) == 0 {
		return 0, nil
	}
	// Checked again: an upload may have reserved one of them before its lock was taken.
	rows, err := conn.Query(ctx, `SELECT b.digest FROM blobs b WHERE `+orphanBlob+` AND b.digest = ANY($3) ORDER BY b.digest`,
		storeID, grace.Seconds(), locked)
	if err != nil {
		return 0, fmt.Errorf("check orphan blobs of store %d: %w", storeID, err)
	}
	orphans, err := pgx.CollectRows(rows, pgx.RowTo[blob.Digest])
	if err != nil {
		return 0, fmt.Errorf("check orphan blobs of store %d: %w", storeID, err)
	}
	var deleted []string
	var failure error
	for _, d := range orphans {
		if err := del(d); err != nil {
			failure = fmt.Errorf("delete blob %s: %w", d, err)
			break
		}
		deleted = append(deleted, string(d))
	}
	if len(deleted) > 0 {
		if _, err := conn.Exec(ctx, `DELETE FROM blobs WHERE blob_store_id = $1 AND digest = ANY($2)`, storeID, deleted); err != nil {
			return 0, fmt.Errorf("forget blobs of store %d: %w", storeID, err)
		}
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		return len(deleted), fmt.Errorf("unlock blobs of store %d: %w", storeID, err)
	}
	return len(deleted), failure
}
