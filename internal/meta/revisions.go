// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// Revision is a version of a project a repository holds, as a Git commit is: its hash, and the one it follows.
type Revision struct {
	ID           int64
	RepositoryID int64
	Project      string
	Hash         string
	// Parent is the hash of the revision it follows, empty for the first.
	Parent    string
	Message   string
	CreatedAt time.Time
	// RefreshedAt is when the ref it was read through was last read from a remote, zero when read by hash.
	RefreshedAt time.Time
}

// RevisionFile is a file of a revision, by the SHA-256 of its content.
type RevisionFile struct {
	Path   string
	Digest blob.Digest
	Size   int64
}

// RefKind says whether a ref moves with each commit, as a branch does, or stays, as a tag does.
type RefKind string

const (
	Branch RefKind = "branch"
	Tag    RefKind = "tag"
)

// Ref names a revision of a project.
type Ref struct {
	Kind RefKind
	Name string
	Hash string
}

// FileChange is what a commit does to one path: adds or replaces a file, deletes it, or deletes a folder.
type FileChange struct {
	Path         string
	Digest       blob.Digest
	Size         int64
	Delete       bool
	DeleteFolder bool
}

// CommitInput is a commit of a project on one of its branches.
type CommitInput struct {
	Repository Repository
	Project    string
	Branch     string
	Hash       string
	Message    string
	// Parent, when set, is the head the commit was prepared on: another head refuses it.
	Parent string
	// Create lets the commit start the branch when the project has no revision yet.
	Create  bool
	Changes []FileChange
	// Mirror, when set, is the prefix under which the branch's files are kept as assets, for the pages.
	Mirror string
	// Readable are the repositories the committer may read: a file names content the repository received, or
	// that one of them holds.
	Readable []int64
}

// revisionColumns reads a revision v with its parent's hash.
const revisionColumns = `v.id, v.repository_id, v.project, v.hash, coalesce(p.hash, ''), v.message, v.created_at`

func scanRevision(
	row pgx.Row,
	extra ...any,
) (Revision, error) {
	var r Revision
	err := row.Scan(append([]any{&r.ID, &r.RepositoryID, &r.Project, &r.Hash, &r.Parent, &r.Message, &r.CreatedAt}, extra...)...)
	return r, err
}

// CommitRevision records a revision of in.Project on in.Branch: the files of the branch's head with in.Changes
// applied. Every file added must name content the repository received, or that a repository in.Readable holds,
// as a blob or as a Xet file, else the commit is refused with ErrMissingContent; its size is the content's. A
// head other than in.Parent refuses it with ErrConflict. A commit changing nothing of its head records nothing
// and returns the head.
func (db *DB) CommitRevision(
	ctx context.Context,
	in CommitInput,
) (Revision, error) {
	var rev Revision
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var head *int64
		var headHash string
		err := tx.QueryRow(ctx, `SELECT f.revision_id, v.hash FROM revision_refs f JOIN revisions v ON v.id = f.revision_id
			WHERE f.repository_id = $1 AND f.project = $2 AND f.kind = 'branch' AND f.name = $3 FOR UPDATE OF f`,
			in.Repository.ID, in.Project, in.Branch).Scan(&head, &headHash)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := startable(ctx, tx, in); err != nil {
				return err
			}
		case err != nil:
			return fmt.Errorf("read the head of %s: %w", in.Branch, err)
		case in.Parent != "" && in.Parent != headHash:
			return fmt.Errorf("%w: %s moved to %s since %s", ErrConflict, in.Branch, headHash, in.Parent)
		}
		// Never nil: PostgreSQL reads a nil array as NULL, and a path compared with NULL keeps no file.
		added := []FileChange{}
		removed, folders := []string{}, []string{}
		for _, c := range in.Changes {
			switch {
			case c.DeleteFolder:
				folders = append(folders, strings.TrimSuffix(c.Path, "/")+"/")
			case c.Delete:
				removed = append(removed, c.Path)
			default:
				added = append(added, c)
				removed = append(removed, c.Path)
			}
		}
		if err := holdPossessed(ctx, tx, in.Repository, added, in.Readable); err != nil {
			return err
		}
		if head != nil {
			unchanged, err := changesNothing(ctx, tx, *head, added, removed, folders)
			if err != nil {
				return err
			}
			if unchanged {
				rev, err = scanRevision(tx.QueryRow(ctx, `SELECT `+revisionColumns+` FROM revisions v LEFT JOIN revisions p ON p.id = v.parent_id
					WHERE v.id = $1`, *head))
				return err
			}
		}
		rev, err = scanRevision(tx.QueryRow(ctx, `WITH v AS (INSERT INTO revisions (repository_id, project, hash, parent_id, message)
			VALUES ($1, $2, $3, $4, $5) RETURNING *) SELECT `+revisionColumns+` FROM v LEFT JOIN revisions p ON p.id = v.parent_id`,
			in.Repository.ID, in.Project, in.Hash, head, in.Message))
		if err != nil {
			return fmt.Errorf("record revision %s: %w", in.Hash, Conflict(err))
		}
		if head != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO revision_files (revision_id, path, digest, size)
				SELECT $1, path, digest, size FROM revision_files WHERE revision_id = $2 AND NOT path = ANY($3)
					AND NOT EXISTS (SELECT 1 FROM unnest($4::text[]) d WHERE starts_with(path, d))`,
				rev.ID, *head, removed, folders); err != nil {
				return fmt.Errorf("carry the files of %s: %w", headHash, err)
			}
		}
		if err := insertRevisionFiles(ctx, tx, rev.ID, added); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO revision_refs (repository_id, project, kind, name, revision_id) VALUES ($1, $2, 'branch', $3, $4)
			ON CONFLICT (repository_id, project, kind, name) DO UPDATE SET revision_id = $4, refreshed_at = now()`,
			in.Repository.ID, in.Project, in.Branch, rev.ID); err != nil {
			return fmt.Errorf("move %s: %w", in.Branch, err)
		}
		if in.Mirror == "" {
			return nil
		}
		return mirror(ctx, tx, in.Repository, in.Mirror, added, removed, folders)
	})
	if err != nil {
		return Revision{}, fmt.Errorf("commit to %s of %s: %w", in.Branch, in.Project, err)
	}
	return rev, nil
}

// startable refuses a commit to a missing branch, unless it may start the project's first.
func startable(
	ctx context.Context,
	tx pgx.Tx,
	in CommitInput,
) error {
	if !in.Create {
		return fmt.Errorf("branch %s of %s: %w", in.Branch, in.Project, ErrNotFound)
	}
	var started bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM revisions WHERE repository_id = $1 AND project = $2)`,
		in.Repository.ID, in.Project).Scan(&started); err != nil {
		return fmt.Errorf("read the revisions of %s: %w", in.Project, err)
	}
	if started {
		return fmt.Errorf("branch %s of %s: %w", in.Branch, in.Project, ErrNotFound)
	}
	return nil
}

func insertRevisionFiles(
	ctx context.Context,
	tx pgx.Tx,
	revisionID int64,
	files []FileChange,
) error {
	if len(files) == 0 {
		return nil
	}
	paths := make([]string, len(files))
	digests := make([]string, len(files))
	sizes := make([]int64, len(files))
	for i, f := range files {
		paths[i], digests[i], sizes[i] = f.Path, string(f.Digest), f.Size
	}
	_, err := tx.Exec(ctx, `INSERT INTO revision_files (revision_id, path, digest, size)
		SELECT $1, * FROM unnest($2::text[], $3::text[], $4::bigint[])
		ON CONFLICT (revision_id, path) DO UPDATE SET digest = EXCLUDED.digest, size = EXCLUDED.size`, revisionID, paths, digests, sizes)
	if err != nil {
		return fmt.Errorf("record the files of revision %d: %w", revisionID, err)
	}
	return nil
}

// changesNothing reports whether the changes of a commit leave the files of its head as they are: every file
// added already there with its content, and nothing deleted there.
func changesNothing(
	ctx context.Context,
	tx pgx.Tx,
	head int64,
	added []FileChange,
	removed []string,
	folders []string,
) (bool, error) {
	paths := make([]string, len(added))
	digests := make([]string, len(added))
	for i, f := range added {
		paths[i], digests[i] = f.Path, string(f.Digest)
	}
	var changes bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM unnest($2::text[], $3::text[]) a(path, digest) WHERE NOT EXISTS (
			SELECT 1 FROM revision_files f WHERE f.revision_id = $1 AND f.path = a.path AND f.digest = a.digest))
		OR EXISTS (SELECT 1 FROM revision_files f WHERE f.revision_id = $1 AND (f.path = ANY($4) AND NOT f.path = ANY($2)
			OR EXISTS (SELECT 1 FROM unnest($5::text[]) d WHERE starts_with(f.path, d))))`, head, paths, digests, removed, folders).Scan(&changes)
	if err != nil {
		return false, fmt.Errorf("compare the commit with its head: %w", err)
	}
	return !changes, nil
}

// possessedBy is, in SQL, whether the content of the digest given as an SQL expression is one repository $1 may
// name: content it received, or that one of the repositories $3, of its blob store, holds as an asset or in a
// revision.
func possessedBy(
	digest string,
) string {
	return `(EXISTS (SELECT 1 FROM revision_uploads u WHERE u.repository_id = $1 AND u.digest = ` + digest + `)
	OR EXISTS (SELECT 1 FROM assets a JOIN repositories r ON r.id = a.repository_id
		WHERE a.repository_id = ANY($3) AND a.blob_digest = ` + digest + ` AND r.blob_store_id = (SELECT blob_store_id FROM repositories WHERE id = $1))
	OR EXISTS (SELECT 1 FROM revision_files f JOIN revisions v ON v.id = f.revision_id JOIN repositories r ON r.id = v.repository_id
		WHERE v.repository_id = ANY($3) AND f.digest = ` + digest + ` AND r.blob_store_id = (SELECT blob_store_id FROM repositories WHERE id = $1)))`
}

// holdPossessed holds, in tx, the content files name, which the repository may name: received there or held by
// one of readable; content it only knows the SHA-256 of is ErrMissingContent, as content never uploaded. It sets
// the size of each file to its content's.
func holdPossessed(
	ctx context.Context,
	tx pgx.Tx,
	repo Repository,
	files []FileChange,
	readable []int64,
) error {
	if len(files) == 0 {
		return nil
	}
	digests := make([]string, len(files))
	for i, f := range files {
		digests[i] = string(f.Digest)
	}
	var missing string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT d FROM unnest($2::text[]) d WHERE NOT `+possessedBy("d")+` LIMIT 1), '')`,
		repo.ID, digests, readable).Scan(&missing); err != nil {
		return fmt.Errorf("read what the repository may name: %w", err)
	}
	if missing != "" {
		i := slices.IndexFunc(files, func(f FileChange) bool {
			return string(f.Digest) == missing
		})
		return fmt.Errorf("%s: %s: %w", files[i].Path, missing, ErrMissingContent)
	}
	sizes, err := holdContents(ctx, tx, repo.BlobStoreID, digests)
	if err != nil {
		return err
	}
	for i := range files {
		files[i].Size = sizes[files[i].Digest]
	}
	return nil
}

func (db *DB) RecordUpload(
	ctx context.Context,
	repositoryID int64,
	digest blob.Digest,
) error {
	return db.RecordUploads(ctx, repositoryID, []blob.Digest{digest})
}

// RecordUploads records that a repository received the content of digests, for a commit to name.
func (db *DB) RecordUploads(
	ctx context.Context,
	repositoryID int64,
	digests []blob.Digest,
) error {
	keys := make([]string, len(digests))
	for i, d := range digests {
		keys[i] = string(d)
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO revision_uploads (repository_id, digest) SELECT $1, unnest($2::text[])
		ON CONFLICT (repository_id, digest) DO UPDATE SET received_at = now()`, repositoryID, slices.Compact(slices.Sorted(slices.Values(keys))))
	if err != nil {
		return fmt.Errorf("record the uploads of repository %d: %w", repositoryID, err)
	}
	return nil
}

// forgetUploads forgets the uploads to the repositories of a store received longer ago than grace, and never
// within uploadGrace: their content stays, held by what names it, but a commit may no longer name it by them.
func (db *DB) forgetUploads(
	ctx context.Context,
	storeID int64,
	grace time.Duration,
) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM revision_uploads u USING repositories r WHERE r.id = u.repository_id AND r.blob_store_id = $1
		AND u.received_at < now() - make_interval(secs => $2)`, storeID, max(grace, uploadGrace).Seconds())
	if err != nil {
		return fmt.Errorf("forget the uploads of store %d: %w", storeID, err)
	}
	return nil
}

// Possessed returns those of digests a repository may name in a commit and its blob store holds: content it
// received, or that one of readable holds.
func (db *DB) Possessed(
	ctx context.Context,
	repo Repository,
	digests []blob.Digest,
	readable []int64,
) (map[blob.Digest]bool, error) {
	keys := make([]string, len(digests))
	for i, d := range digests {
		keys[i] = string(d)
	}
	rows, err := db.pool.Query(ctx, `SELECT d FROM unnest($2::text[]) d WHERE `+possessedBy("d")+`
		AND (EXISTS (SELECT 1 FROM blobs WHERE blob_store_id = $4 AND digest = d) OR EXISTS (SELECT 1 FROM xet_files WHERE blob_store_id = $4 AND digest = d))`,
		repo.ID, keys, readable, repo.BlobStoreID)
	if err != nil {
		return nil, fmt.Errorf("read what the repository may name: %w", err)
	}
	held := map[blob.Digest]bool{}
	var d blob.Digest
	if _, err := pgx.ForEachRow(rows, []any{&d}, func() error {
		held[d] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the repository may name: %w", err)
	}
	return held, nil
}

// holdContents takes, in tx, the content of digests its blob store holds, and renews it so the purge spares it;
// it returns the size of each, or ErrMissingContent for a digest held neither as a blob nor as a Xet file. The
// locks go in digest order, so that two transactions holding the same contents never wait for each other.
func holdContents(
	ctx context.Context,
	tx pgx.Tx,
	storeID int64,
	digests []string,
) (map[blob.Digest]int64, error) {
	keys := slices.Compact(slices.Sorted(slices.Values(digests)))
	// PostgreSQL calls a volatile function of the select list after its ORDER BY: the locks follow the order.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+blobLock("$1::bigint", "d")+`) FROM unnest($2::text[]) WITH ORDINALITY u(d, n)
		ORDER BY n`, storeID, keys); err != nil {
		return nil, fmt.Errorf("lock blobs: %w", err)
	}
	rows, err := tx.Query(ctx, `WITH b AS (UPDATE blobs SET written_at = now() WHERE blob_store_id = $1 AND digest = ANY($2) RETURNING digest, size),
		x AS (UPDATE xet_files SET written_at = now() WHERE blob_store_id = $1 AND digest = ANY($2) AND digest NOT IN (SELECT digest FROM b)
			RETURNING digest, size)
		SELECT digest, size FROM b UNION ALL SELECT digest, size FROM x`, storeID, keys)
	if err != nil {
		return nil, fmt.Errorf("hold contents: %w", err)
	}
	sizes := map[blob.Digest]int64{}
	var d blob.Digest
	var size int64
	if _, err := pgx.ForEachRow(rows, []any{&d, &size}, func() error {
		sizes[d] = size
		return nil
	}); err != nil {
		return nil, fmt.Errorf("hold contents: %w", err)
	}
	for _, k := range keys {
		if _, ok := sizes[blob.Digest(k)]; !ok {
			return nil, fmt.Errorf("%s: %w", k, ErrMissingContent)
		}
	}
	return sizes, nil
}

// mirror keeps, in tx, the files a commit added and removed as the assets of repo under prefix.
func mirror(
	ctx context.Context,
	tx pgx.Tx,
	repo Repository,
	prefix string,
	added []FileChange,
	removed []string,
	folders []string,
) error {
	gone := make([]string, len(removed))
	for i, p := range removed {
		gone[i] = prefix + p
	}
	under := make([]string, len(folders))
	for i, f := range folders {
		under[i] = prefix + f
	}
	if _, err := tx.Exec(ctx, `DELETE FROM assets WHERE repository_id = $1 AND (path = ANY($2)
		OR EXISTS (SELECT 1 FROM unnest($3::text[]) d WHERE starts_with(path, d)))`, repo.ID, gone, under); err != nil {
		return fmt.Errorf("remove the assets of %s: %w", prefix, err)
	}
	if len(added) == 0 {
		return nil
	}
	paths := make([]string, len(added))
	digests := make([]string, len(added))
	sizes := make([]int64, len(added))
	events := make([]AssetEvent, len(added))
	for i, f := range added {
		paths[i], digests[i], sizes[i] = prefix+f.Path, string(f.Digest), f.Size
		events[i] = AssetEvent{RepositoryID: repo.ID, Repository: repo.QualifiedName(), Path: paths[i], Size: f.Size}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO assets (repository_id, path, blob_digest, size, content_type)
		SELECT $1, p, d, s, 'application/octet-stream' FROM unnest($2::text[], $3::text[], $4::bigint[]) u(p, d, s)`,
		repo.ID, paths, digests, sizes); err != nil {
		return fmt.Errorf("record the assets of %s: %w", prefix, err)
	}
	return notifyAssetsSaved(ctx, tx, events)
}

// ResolveRevision returns the revision of project that rev names: a hash of 40 hex digits, else a branch, else
// a tag, or ErrNotFound.
func (db *DB) ResolveRevision(
	ctx context.Context,
	repositoryID int64,
	project string,
	rev string,
) (Revision, error) {
	var r Revision
	var err error
	if isRevisionHash(rev) {
		r, err = scanRevision(db.pool.QueryRow(ctx, `SELECT `+revisionColumns+` FROM revisions v LEFT JOIN revisions p ON p.id = v.parent_id
			WHERE v.repository_id = $1 AND v.project = $2 AND v.hash = $3`, repositoryID, project, rev))
	} else {
		r, err = scanRevision(db.pool.QueryRow(ctx, `SELECT `+revisionColumns+`, f.refreshed_at FROM revision_refs f
			JOIN revisions v ON v.id = f.revision_id LEFT JOIN revisions p ON p.id = v.parent_id
			WHERE f.repository_id = $1 AND f.project = $2 AND f.name = $3 ORDER BY f.kind LIMIT 1`, repositoryID, project, rev), &r.RefreshedAt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Revision{}, fmt.Errorf("revision %s of %s: %w", rev, project, ErrNotFound)
	}
	if err != nil {
		return Revision{}, fmt.Errorf("read revision %s of %s: %w", rev, project, err)
	}
	return r, nil
}

// isRevisionHash reports whether rev reads as a revision hash rather than a ref.
func isRevisionHash(
	rev string,
) bool {
	if len(rev) != 40 {
		return false
	}
	for _, c := range rev {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// RevisionFiles lists the files of a revision under prefix, a folder ending in / or empty for all, in path
// order after the path after, at most limit.
func (db *DB) RevisionFiles(
	ctx context.Context,
	revisionID int64,
	prefix string,
	after string,
	limit int,
) ([]RevisionFile, error) {
	rows, err := db.pool.Query(ctx, `SELECT path, digest, size FROM revision_files
		WHERE revision_id = $1 AND starts_with(path, $2) AND path > $3 ORDER BY path LIMIT $4`, revisionID, prefix, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list the files of revision %d: %w", revisionID, err)
	}
	return collectRevisionFiles(rows, revisionID)
}

// RevisionFilesAt returns the files of a revision at paths, those it lacks left out.
func (db *DB) RevisionFilesAt(
	ctx context.Context,
	revisionID int64,
	paths []string,
) ([]RevisionFile, error) {
	rows, err := db.pool.Query(ctx, `SELECT path, digest, size FROM revision_files WHERE revision_id = $1 AND path = ANY($2) ORDER BY path`,
		revisionID, paths)
	if err != nil {
		return nil, fmt.Errorf("read the files of revision %d: %w", revisionID, err)
	}
	return collectRevisionFiles(rows, revisionID)
}

func collectRevisionFiles(
	rows pgx.Rows,
	revisionID int64,
) ([]RevisionFile, error) {
	files, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RevisionFile, error) {
		var f RevisionFile
		err := row.Scan(&f.Path, &f.Digest, &f.Size)
		return f, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the files of revision %d: %w", revisionID, err)
	}
	return files, nil
}

// Refs lists the branches and tags of project, by kind then name.
func (db *DB) Refs(
	ctx context.Context,
	repositoryID int64,
	project string,
) ([]Ref, error) {
	rows, err := db.pool.Query(ctx, `SELECT f.kind, f.name, v.hash FROM revision_refs f JOIN revisions v ON v.id = f.revision_id
		WHERE f.repository_id = $1 AND f.project = $2 ORDER BY f.kind, f.name`, repositoryID, project)
	if err != nil {
		return nil, fmt.Errorf("list the refs of %s: %w", project, err)
	}
	refs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Ref, error) {
		var r Ref
		err := row.Scan(&r.Kind, &r.Name, &r.Hash)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the refs of %s: %w", project, err)
	}
	return refs, nil
}

// SetRef points the ref kind name of project at the revision of hash; a tag already pointing elsewhere is
// ErrConflict, as a tag never moves.
func (db *DB) SetRef(
	ctx context.Context,
	repositoryID int64,
	project string,
	kind RefKind,
	name string,
	hash string,
) error {
	move := `DO UPDATE SET revision_id = EXCLUDED.revision_id, refreshed_at = now()`
	if kind == Tag {
		move = `DO UPDATE SET refreshed_at = now() WHERE revision_refs.revision_id = EXCLUDED.revision_id`
	}
	tag, err := db.pool.Exec(ctx, `INSERT INTO revision_refs (repository_id, project, kind, name, revision_id)
		SELECT $1, $2, $3, $4, id FROM revisions WHERE repository_id = $1 AND project = $2 AND hash = $5
		ON CONFLICT (repository_id, project, kind, name) `+move, repositoryID, project, kind, name, hash)
	if err != nil {
		return fmt.Errorf("point %s %s of %s at %s: %w", kind, name, project, hash, err)
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM revisions WHERE repository_id = $1 AND project = $2 AND hash = $3)`,
			repositoryID, project, hash).Scan(&exists); err != nil {
			return fmt.Errorf("read revision %s of %s: %w", hash, project, err)
		}
		if !exists {
			return fmt.Errorf("revision %s of %s: %w", hash, project, ErrNotFound)
		}
		return fmt.Errorf("%w: tag %s of %s points at another revision", ErrConflict, name, project)
	}
	return nil
}

// DeleteRef removes the ref kind name of project, or returns ErrNotFound.
func (db *DB) DeleteRef(
	ctx context.Context,
	repositoryID int64,
	project string,
	kind RefKind,
	name string,
) error {
	tag, err := db.pool.Exec(ctx, `DELETE FROM revision_refs WHERE repository_id = $1 AND project = $2 AND kind = $3 AND name = $4`,
		repositoryID, project, kind, name)
	if err != nil {
		return fmt.Errorf("delete %s %s of %s: %w", kind, name, project, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s %s of %s: %w", kind, name, project, ErrNotFound)
	}
	return nil
}

// RecordRevision records, as a proxy learns it from its remote, a revision of project and its files, those it
// already holds kept; every file must name content its blob store holds, or ErrMissingContent. The files are
// also kept as the assets of repo under mirror, when set, so the pages show what the proxy holds.
func (db *DB) RecordRevision(
	ctx context.Context,
	repo Repository,
	project string,
	hash string,
	files []RevisionFile,
	mirrorPrefix string,
) (Revision, error) {
	var rev Revision
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		rev, err = scanRevision(tx.QueryRow(ctx, `WITH v AS (INSERT INTO revisions (repository_id, project, hash) VALUES ($1, $2, $3)
			ON CONFLICT (repository_id, project, hash) DO UPDATE SET hash = EXCLUDED.hash RETURNING *)
			SELECT `+revisionColumns+` FROM v LEFT JOIN revisions p ON p.id = v.parent_id`, repo.ID, project, hash))
		if err != nil {
			return fmt.Errorf("record revision %s: %w", hash, err)
		}
		if len(files) == 0 {
			return nil
		}
		changes := make([]FileChange, len(files))
		digests := make([]string, len(files))
		paths := make([]string, len(files))
		for i, f := range files {
			digests[i], paths[i] = string(f.Digest), f.Path
		}
		sizes, err := holdContents(ctx, tx, repo.BlobStoreID, digests)
		if err != nil {
			return err
		}
		// Sized by their content, as a commit's files are.
		for i, f := range files {
			changes[i] = FileChange{Path: f.Path, Digest: f.Digest, Size: sizes[f.Digest]}
		}
		if err := insertRevisionFiles(ctx, tx, rev.ID, changes); err != nil {
			return err
		}
		if mirrorPrefix == "" {
			return nil
		}
		return mirror(ctx, tx, repo, mirrorPrefix, changes, paths, []string{})
	})
	if err != nil {
		return Revision{}, fmt.Errorf("record revision %s of %s: %w", hash, project, err)
	}
	return rev, nil
}
