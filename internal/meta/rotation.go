// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// wrappedKey is a key a KEK wraps in a row: an organization's key or a user's DEK.
type wrappedKey struct {
	ID      int64
	KEKID   int32
	Wrapped []byte
}

// RewrapKeys wraps under the current KEK the keys an older KEK wraps, the organizations' keys and the users'
// DEKs, in one transaction; the values they open are not rewritten. It returns how many keys it rewrapped.
func (db *DB) RewrapKeys(
	ctx context.Context,
) (int, error) {
	rewrapped := 0
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		orgs, err := rewrap(ctx, tx, db.keys, orgsTable, "key_wrapped", orgKeyAAD)
		if err != nil {
			return err
		}
		users, err := rewrap(ctx, tx, db.keys, usersTable, "dek", userDEKAAD)
		rewrapped = orgs + users
		return err
	})
	if err != nil {
		return 0, err
	}
	return rewrapped, nil
}

// rewrap rewraps the keys that the rows of table hold in keyColumn, bound to them by keyAAD.
func rewrap(
	ctx context.Context,
	tx pgx.Tx,
	keys *seal.Keyring,
	table string,
	keyColumn string,
	keyAAD func(int64) string,
) (int, error) {
	rows, err := tx.Query(ctx, `SELECT id, kek_id, `+keyColumn+` FROM `+table+` WHERE kek_id <> $1 FOR UPDATE`, keys.Current())
	if err != nil {
		return 0, fmt.Errorf("read the keys of %s to rewrap: %w", table, err)
	}
	old, err := pgx.CollectRows(rows, pgx.RowToStructByPos[wrappedKey])
	if err != nil {
		return 0, fmt.Errorf("scan the keys of %s to rewrap: %w", table, err)
	}
	if len(old) == 0 {
		return 0, nil
	}
	ids := make([]int64, len(old))
	kekIDs := make([]int32, len(old))
	wrapped := make([][]byte, len(old))
	for i, k := range old {
		where := keyAAD(k.ID)
		key, err := keys.Unwrap(k.KEKID, k.Wrapped, where)
		if err != nil {
			return 0, fmt.Errorf("open %s: %w", where, err)
		}
		if kekIDs[i], wrapped[i], err = keys.Wrap(key, where); err != nil {
			return 0, err
		}
		ids[i] = k.ID
	}
	if _, err := tx.Exec(ctx, `UPDATE `+table+` t SET kek_id = v.kek_id, `+keyColumn+` = v.wrapped
		FROM unnest($1::bigint[], $2::integer[], $3::bytea[]) AS v(id, kek_id, wrapped) WHERE t.id = v.id`, ids, kekIDs, wrapped); err != nil {
		return 0, fmt.Errorf("rewrap the keys of %s: %w", table, err)
	}
	return len(old), nil
}
