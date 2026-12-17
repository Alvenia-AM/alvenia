// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// userBatch is how many users one transaction renews, so a long renewal never holds every row at once.
const userBatch = 500

// KeyRotation counts what a rotation did.
type KeyRotation struct {
	// Rewrapped are the keys a KEK wraps, moved under the newest one.
	Rewrapped int
	// OrgKeys are the organization keys renewed.
	OrgKeys int
	// DEKs are the data keys renewed, their values sealed again.
	DEKs int
	// Reindexed are the user names indexed again under the newest index key.
	Reindexed int
}

// KeyRenewal says what a rotation renews.
type KeyRenewal struct {
	// MaxAge is the age past which an organization key or a DEK is renewed; zero renews them all.
	MaxAge time.Duration
	// Reindex indexes again the user names an older index key indexes.
	Reindex bool
}

// RotateKeys moves every key under the newest KEK, then renews the organization keys and the DEKs older than
// MaxAge, an organization per transaction and users by batches, so a rotation stopped midway resumes where it
// stopped. Names are indexed again in one transaction: the uniqueness of names relies on one index key.
func (db *DB) RotateKeys(
	ctx context.Context,
	renew KeyRenewal,
) (KeyRotation, error) {
	var r KeyRotation
	var err error
	if r.Rewrapped, err = db.RewrapKeys(ctx); err != nil {
		return r, err
	}
	// Taken from the database's clock, which dates the renewals, and fixed once for the whole pass.
	var cutoff time.Time
	if err := db.pool.QueryRow(ctx, `SELECT now() - $1::interval`, renew.MaxAge).Scan(&cutoff); err != nil {
		return r, fmt.Errorf("read the date keys are due from: %w", err)
	}
	if r.OrgKeys, r.DEKs, err = db.renewOrganizations(ctx, cutoff); err != nil {
		return r, err
	}
	users, err := db.renewUserDEKs(ctx, cutoff)
	r.DEKs += users
	if err != nil {
		return r, err
	}
	if renew.Reindex {
		r.Reindexed, err = db.reindexUsers(ctx)
	}
	return r, err
}

// renewOrganizations renews, organization by organization, the keys and DEKs last renewed before cutoff.
func (db *DB) renewOrganizations(
	ctx context.Context,
	cutoff time.Time,
) (int, int, error) {
	rows, err := db.pool.Query(ctx, `SELECT o.id FROM organizations o WHERE o.key_rotated_at <= $1 OR o.dek_rotated_at <= $1
		OR o.id IN (SELECT d.organization_id FROM `+ownedAges()+` d WHERE d.dek_rotated_at <= $1) ORDER BY o.id`, cutoff)
	if err != nil {
		return 0, 0, fmt.Errorf("list the organizations whose keys are due: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, 0, fmt.Errorf("read the organizations whose keys are due: %w", err)
	}
	orgKeys, deks := 0, 0
	for _, id := range ids {
		var renewed bool
		var n int
		err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
			var err error
			renewed, n, err = renewOrganization(ctx, tx, db.keys, id, cutoff)
			return err
		})
		if err != nil {
			return orgKeys, deks, err
		}
		// Counted once committed only.
		if renewed {
			orgKeys++
		}
		deks += n
	}
	return orgKeys, deks, nil
}

// sealedRow is a row of an organization with one sealed column: its id, wrapped DEK and sealed value.
type sealedRow struct {
	ID    int64
	DEK   []byte
	Value []byte
	Due   bool
}

// renewRow opens the DEK of a row under oldKey, renews it when due, sealing its value again, and wraps it under
// newKey; it returns the new DEK and value.
func renewRow(
	table string,
	column string,
	r sealedRow,
	oldKey []byte,
	newKey []byte,
) (sealedRow, error) {
	key, err := openRowKey(table, r.ID, oldKey, r.DEK)
	if err != nil {
		return r, err
	}
	if r.Due {
		value, err := key.open(column, r.Value)
		if err != nil {
			return r, err
		}
		key = newRowKey(table, r.ID)
		if r.Value, err = key.seal(column, value); err != nil {
			return r, err
		}
	}
	r.DEK, err = key.wrapIn(newKey)
	return r, err
}

// renewOrganization renews in tx the key of the organization id when due, and the DEKs of its row and of the
// rows it owns (ownedRows) that are due; it says whether the key was renewed and counts the DEKs.
func renewOrganization(
	ctx context.Context,
	tx pgx.Tx,
	keys *seal.Keyring,
	id int64,
	cutoff time.Time,
) (bool, int, error) {
	var kekID int32
	var wrapped []byte
	var keyDue bool
	org := sealedRow{ID: id}
	err := tx.QueryRow(ctx, `SELECT kek_id, key_wrapped, key_rotated_at <= $2, dek, name_sealed, dek_rotated_at <= $2
		FROM organizations WHERE id = $1 FOR UPDATE`, id, cutoff).Scan(&kekID, &wrapped, &keyDue, &org.DEK, &org.Value, &org.Due)
	if err != nil {
		return false, 0, fmt.Errorf("read the key of organization %d: %w", id, err)
	}
	oldKey, err := openOrgKey(keys, id, kekID, wrapped)
	if err != nil {
		return false, 0, err
	}
	newKey := oldKey
	if keyDue {
		newKey = seal.NewKey()
		if kekID, wrapped, err = keys.Wrap(newKey, orgKeyAAD(id)); err != nil {
			return false, 0, err
		}
	}
	deks := 0
	// The organization's own row is rewritten only when its key or its DEK is due, not for a blob store alone.
	if keyDue || org.Due {
		if org, err = renewRow(orgsTable, orgNameColumn, org, oldKey, newKey); err != nil {
			return false, 0, err
		}
		if org.Due {
			deks++
		}
		if _, err := tx.Exec(ctx, `UPDATE organizations SET kek_id = $2, key_wrapped = $3, dek = $4, name_sealed = $5,
			key_rotated_at = CASE WHEN $6 THEN now() ELSE key_rotated_at END, dek_rotated_at = CASE WHEN $7 THEN now() ELSE dek_rotated_at END
			WHERE id = $1`, id, kekID, wrapped, org.DEK, org.Value, keyDue, org.Due); err != nil {
			return false, 0, fmt.Errorf("renew the keys of organization %d: %w", id, err)
		}
	}
	for _, o := range ownedRows {
		n, err := renewOwnedRows(ctx, tx, o, id, cutoff, keyDue, oldKey, newKey)
		if err != nil {
			return false, 0, err
		}
		deks += n
	}
	return keyDue, deks, nil
}

// owned is a table of rows an organization owns, each sealed under a DEK wrapped in its key.
type owned struct {
	table  string
	column string
	// ages selects organization_id and dek_rotated_at of every row, to find and count the DEKs due.
	ages string
	// rows selects id, dek, the sealed value and whether its DEK is due, for $1 the organization, $2 the
	// cutoff and $3 whether its key is renewed, which rewraps every DEK.
	rows string
	// update writes the renewed rows, unnest($1 ids, $2 deks, $3 values, $4 due) AS v(id, dek, value, due).
	update string
}

// ownedRows are the tables whose DEKs an organization's key wraps, renewed with it.
var ownedRows = []owned{
	{
		table: storesTable, column: configColumn,
		ages: `SELECT organization_id, dek_rotated_at FROM blob_stores`,
		rows: `SELECT id, dek, config_sealed, dek_rotated_at <= $2 FROM blob_stores
			WHERE organization_id = $1 AND (dek_rotated_at <= $2 OR $3) FOR UPDATE`,
		update: `UPDATE blob_stores b SET dek = v.dek, config_sealed = v.value,
			dek_rotated_at = CASE WHEN v.due THEN now() ELSE b.dek_rotated_at END
			FROM unnest($1::bigint[], $2::bytea[], $3::bytea[], $4::boolean[]) AS v(id, dek, value, due) WHERE b.id = v.id`,
	},
	{
		table: signingTable, column: signingColumn,
		ages: `SELECT r.organization_id, k.dek_rotated_at FROM signing_keys k JOIN repositories r ON r.id = k.repository_id`,
		rows: `SELECT k.id, k.dek, k.key_sealed, k.dek_rotated_at <= $2 FROM signing_keys k JOIN repositories r ON r.id = k.repository_id
			WHERE r.organization_id = $1 AND (k.dek_rotated_at <= $2 OR $3) FOR UPDATE OF k`,
		update: `UPDATE signing_keys k SET dek = v.dek, key_sealed = v.value,
			dek_rotated_at = CASE WHEN v.due THEN now() ELSE k.dek_rotated_at END
			FROM unnest($1::bigint[], $2::bytea[], $3::bytea[], $4::boolean[]) AS v(id, dek, value, due) WHERE k.id = v.id`,
	},
	{
		table: remoteTable, column: remoteColumn,
		ages: `SELECT r.organization_id, c.dek_rotated_at FROM remote_credentials c JOIN repositories r ON r.id = c.repository_id`,
		rows: `SELECT c.repository_id, c.dek, c.credentials_sealed, c.dek_rotated_at <= $2 FROM remote_credentials c
			JOIN repositories r ON r.id = c.repository_id
			WHERE r.organization_id = $1 AND (c.dek_rotated_at <= $2 OR $3) FOR UPDATE OF c`,
		update: `UPDATE remote_credentials c SET dek = v.dek, credentials_sealed = v.value,
			dek_rotated_at = CASE WHEN v.due THEN now() ELSE c.dek_rotated_at END
			FROM unnest($1::bigint[], $2::bytea[], $3::bytea[], $4::boolean[]) AS v(id, dek, value, due) WHERE c.repository_id = v.id`,
	},
	{
		table: certificatesTable, column: certificateKeyColumn,
		ages: `SELECT r.organization_id, c.dek_rotated_at FROM remote_certificates c JOIN repositories r ON r.id = c.repository_id`,
		rows: `SELECT c.repository_id, c.dek, c.key_sealed, c.dek_rotated_at <= $2 FROM remote_certificates c
			JOIN repositories r ON r.id = c.repository_id
			WHERE r.organization_id = $1 AND (c.dek_rotated_at <= $2 OR $3) FOR UPDATE OF c`,
		update: `UPDATE remote_certificates c SET dek = v.dek, key_sealed = v.value,
			dek_rotated_at = CASE WHEN v.due THEN now() ELSE c.dek_rotated_at END
			FROM unnest($1::bigint[], $2::bytea[], $3::bytea[], $4::boolean[]) AS v(id, dek, value, due) WHERE c.repository_id = v.id`,
	},
}

// ownedAges selects organization_id and dek_rotated_at of the rows of every table of ownedRows.
func ownedAges() string {
	ages := make([]string, len(ownedRows))
	for i, o := range ownedRows {
		ages[i] = o.ages
	}
	return "(" + strings.Join(ages, " UNION ALL ") + ")"
}

// renewOwnedRows renews in tx the rows of o the organization id owns: each DEK rewrapped under newKey, and
// renewed when due; it counts the DEKs renewed.
func renewOwnedRows(
	ctx context.Context,
	tx pgx.Tx,
	o owned,
	id int64,
	cutoff time.Time,
	keyDue bool,
	oldKey []byte,
	newKey []byte,
) (int, error) {
	rows, err := tx.Query(ctx, o.rows, id, cutoff, keyDue)
	if err != nil {
		return 0, fmt.Errorf("read the %s of organization %d: %w", o.table, id, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[sealedRow])
	if err != nil {
		return 0, fmt.Errorf("scan the %s of organization %d: %w", o.table, id, err)
	}
	if len(read) == 0 {
		return 0, nil
	}
	ids := make([]int64, len(read))
	dekValues := make([][]byte, len(read))
	values := make([][]byte, len(read))
	due := make([]bool, len(read))
	deks := 0
	for i := range read {
		renewed, err := renewRow(o.table, o.column, read[i], oldKey, newKey)
		if err != nil {
			return 0, err
		}
		ids[i] = renewed.ID
		dekValues[i] = renewed.DEK
		values[i] = renewed.Value
		due[i] = renewed.Due
		if renewed.Due {
			deks++
		}
	}
	if _, err := tx.Exec(ctx, o.update, ids, dekValues, values, due); err != nil {
		return 0, fmt.Errorf("renew the %s keys of organization %d: %w", o.table, id, err)
	}
	return deks, nil
}

// renewUserDEKs renews, by batches walking the ids forward, the DEKs of the users last renewed before cutoff,
// sealing their names again; each batch starts past the last, so the walk ends whatever the clocks say.
func (db *DB) renewUserDEKs(
	ctx context.Context,
	cutoff time.Time,
) (int, error) {
	renewed := 0
	var last int64
	for {
		var due []SealedUserName
		err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT `+UserNameColumns+` FROM users u WHERE u.dek_rotated_at <= $1 AND u.id > $2
				ORDER BY u.id LIMIT $3 FOR UPDATE`, cutoff, last, userBatch)
			if err != nil {
				return fmt.Errorf("read the users whose keys are due: %w", err)
			}
			due, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (SealedUserName, error) {
				var name SealedUserName
				err := row.Scan(name.Targets()...)
				return name, err
			})
			if err != nil {
				return fmt.Errorf("scan the users whose keys are due: %w", err)
			}
			return renewUsers(ctx, tx, db.keys, due)
		})
		if err != nil {
			return renewed, err
		}
		renewed += len(due)
		if len(due) < userBatch {
			return renewed, nil
		}
		last = due[len(due)-1].ID
	}
}

// renewUsers seals the names of the users again under new DEKs.
func renewUsers(
	ctx context.Context,
	tx pgx.Tx,
	keys *seal.Keyring,
	due []SealedUserName,
) error {
	if len(due) == 0 {
		return nil
	}
	ids := make([]int64, len(due))
	kekIDs := make([]int32, len(due))
	deks := make([][]byte, len(due))
	names := make([][]byte, len(due))
	for i, u := range due {
		name, err := u.Open(keys)
		if err != nil {
			return err
		}
		key := newRowKey(usersTable, u.ID)
		if kekIDs[i], deks[i], err = keys.Wrap(key.dek, userDEKAAD(u.ID)); err != nil {
			return err
		}
		if names[i], err = key.seal(usernameColumn, []byte(name)); err != nil {
			return err
		}
		ids[i] = u.ID
	}
	if _, err := tx.Exec(ctx, `UPDATE users u SET kek_id = v.kek_id, dek = v.dek, username_sealed = v.name, dek_rotated_at = now()
		FROM unnest($1::bigint[], $2::integer[], $3::bytea[], $4::bytea[]) AS v(id, kek_id, dek, name) WHERE u.id = v.id`,
		ids, kekIDs, deks, names); err != nil {
		return fmt.Errorf("renew the user keys: %w", err)
	}
	return nil
}

// reindexUsers indexes again, in one transaction, the names indexed under an older index key.
func (db *DB) reindexUsers(
	ctx context.Context,
) (int, error) {
	reindexed := 0
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// One id for the selection, the index and the column it is recorded in.
		current := db.keys.CurrentIndex()
		rows, err := tx.Query(ctx, `SELECT `+UserNameColumns+` FROM users u WHERE u.index_id <> $1 FOR UPDATE`, current)
		if err != nil {
			return fmt.Errorf("read the users to index again: %w", err)
		}
		var ids []int64
		var indexes [][]byte
		var name SealedUserName
		if _, err := pgx.ForEachRow(rows, name.Targets(), func() error {
			plain, err := name.Open(db.keys)
			if err != nil {
				return err
			}
			_, index := db.keys.Index(usernameSpace, plain)
			ids, indexes = append(ids, name.ID), append(indexes, index)
			return nil
		}); err != nil {
			return fmt.Errorf("open the names to index again: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE users u SET username_index = v.index, index_id = $3
			FROM unnest($1::bigint[], $2::bytea[]) AS v(id, index) WHERE u.id = v.id`, ids, indexes, current); err != nil {
			return fmt.Errorf("write the names indexed again: %w", err)
		}
		reindexed = len(ids)
		return nil
	})
	return reindexed, err
}

// KeyStatus tells which keys the database still uses and which are due.
type KeyStatus struct {
	// WrappedBy counts the keys each KEK wraps, by KEK id.
	WrappedBy map[int32]int
	// IndexedBy counts the user names each index key indexes, by index key id.
	IndexedBy map[int32]int
	// DueOrgKeys and DueDEKs are the keys last renewed more than the maximum age ago.
	DueOrgKeys int
	DueDEKs    int
}

// KeyStatus reads which keys are in use and how many are due under maxAge.
func (db *DB) KeyStatus(
	ctx context.Context,
	maxAge time.Duration,
) (KeyStatus, error) {
	var s KeyStatus
	var err error
	if s.WrappedBy, err = db.countByKey(ctx,
		`SELECT kek_id, count(*) FROM (SELECT kek_id FROM organizations UNION ALL SELECT kek_id FROM users) k GROUP BY kek_id`); err != nil {
		return s, err
	}
	if s.IndexedBy, err = db.countByKey(ctx, `SELECT index_id, count(*) FROM users GROUP BY index_id`); err != nil {
		return s, err
	}
	err = db.pool.QueryRow(ctx, `WITH due AS (SELECT now() - $1::interval AS since)
		SELECT (SELECT count(*) FROM organizations, due WHERE key_rotated_at <= since),
			(SELECT count(*) FROM organizations, due WHERE dek_rotated_at <= since)
			+ (SELECT count(*) FROM users, due WHERE dek_rotated_at <= since)
			+ (SELECT count(*) FROM `+ownedAges()+` d, due WHERE d.dek_rotated_at <= since)`, maxAge).Scan(&s.DueOrgKeys, &s.DueDEKs)
	if err != nil {
		return s, fmt.Errorf("count the keys due: %w", err)
	}
	return s, nil
}

// countByKey reads the counts sql gives by key id.
func (db *DB) countByKey(
	ctx context.Context,
	sql string,
) (map[int32]int, error) {
	rows, err := db.pool.Query(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("count the keys in use: %w", err)
	}
	counts := map[int32]int{}
	var id int32
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error {
		counts[id] = n
		return nil
	}); err != nil {
		return nil, fmt.Errorf("count the keys in use: %w", err)
	}
	return counts, nil
}
