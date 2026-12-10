// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// goStepMarker splits a migration whose rows need Go between its two halves of SQL: the step registered under
// its version runs there, in the same transaction.
const goStepMarker = "-- alvenia:go-step"

// goSteps are the Go steps of the migrations, by version.
var goSteps = map[int]func(context.Context, pgx.Tx, *seal.Keyring) error{
	7: sealExistingRows,
}

// plainRow is a row whose value is still in clear.
type plainRow struct {
	ID    int64
	Owner int64
	Value string
}

// sealExistingRows seals the names of the organizations and users and the configurations of the blob stores
// written before values were sealed.
func sealExistingRows(
	ctx context.Context,
	tx pgx.Tx,
	keys *seal.Keyring,
) error {
	orgs, err := plainRows(ctx, tx, `SELECT id, 0, name FROM organizations`)
	if err != nil {
		return err
	}
	orgKeys := make(map[int64][]byte, len(orgs))
	var ids []int64
	var kekIDs []int32
	var wrapped, deks, values [][]byte
	for _, o := range orgs {
		s, key, err := sealOrganization(keys, o.ID, o.Value)
		if err != nil {
			return err
		}
		orgKeys[o.ID] = key
		ids, kekIDs = append(ids, o.ID), append(kekIDs, s.kekID)
		wrapped, deks, values = append(wrapped, s.keyWrapped), append(deks, s.dek), append(values, s.name)
	}
	if _, err := tx.Exec(ctx, `UPDATE organizations o SET kek_id = v.kek_id, key_wrapped = v.key_wrapped, dek = v.dek, name_sealed = v.name
		FROM unnest($1::bigint[], $2::integer[], $3::bytea[], $4::bytea[], $5::bytea[]) AS v(id, kek_id, key_wrapped, dek, name)
		WHERE o.id = v.id`, ids, kekIDs, wrapped, deks, values); err != nil {
		return fmt.Errorf("seal the organizations: %w", err)
	}

	users, err := plainRows(ctx, tx, `SELECT id, 0, username FROM users`)
	if err != nil {
		return err
	}
	ids, kekIDs, deks, values = nil, nil, nil, nil
	var indexes [][]byte
	for _, u := range users {
		s, err := sealUser(keys, u.ID, u.Value)
		if err != nil {
			return err
		}
		ids, kekIDs = append(ids, u.ID), append(kekIDs, s.kekID)
		deks, values, indexes = append(deks, s.dek), append(values, s.name), append(indexes, s.index)
	}
	if _, err := tx.Exec(ctx, `UPDATE users u SET kek_id = v.kek_id, dek = v.dek, username_sealed = v.name, username_index = v.index,
		index_id = $6 FROM unnest($1::bigint[], $2::integer[], $3::bytea[], $4::bytea[], $5::bytea[]) AS v(id, kek_id, dek, name, index)
		WHERE u.id = v.id`, ids, kekIDs, deks, values, indexes, keys.CurrentIndex()); err != nil {
		return fmt.Errorf("seal the users: %w", err)
	}

	stores, err := plainRows(ctx, tx, `SELECT id, organization_id, config::text FROM blob_stores`)
	if err != nil {
		return err
	}
	ids, deks, values = nil, nil, nil
	for _, b := range stores {
		dek, config, err := sealConfig(orgKeys[b.Owner], b.ID, []byte(b.Value))
		if err != nil {
			return err
		}
		ids, deks, values = append(ids, b.ID), append(deks, dek), append(values, config)
	}
	if _, err := tx.Exec(ctx, `UPDATE blob_stores b SET dek = v.dek, config_sealed = v.config
		FROM unnest($1::bigint[], $2::bytea[], $3::bytea[]) AS v(id, dek, config) WHERE b.id = v.id`, ids, deks, values); err != nil {
		return fmt.Errorf("seal the blob stores: %w", err)
	}
	return nil
}

func plainRows(
	ctx context.Context,
	tx pgx.Tx,
	sql string,
) ([]plainRow, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("read the rows to seal: %w", err)
	}
	plain, err := pgx.CollectRows(rows, pgx.RowToStructByPos[plainRow])
	if err != nil {
		return nil, fmt.Errorf("read the rows to seal: %w", err)
	}
	return plain, nil
}
