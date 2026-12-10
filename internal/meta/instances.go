// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
)

// schemaVersion is the newest pre-migration of fsys: with the embedded files, the schema the instances read.
func schemaVersion(
	fsys fs.FS,
) (int, error) {
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return 0, err
	}
	if len(migrations) == 0 {
		return 0, errors.New("no embedded migration")
	}
	return migrations[len(migrations)-1].version, nil
}

// Heartbeat records that the instance id runs as role on this binary's schema, and forgets the instances
// gone for a day.
func (db *DB) Heartbeat(
	ctx context.Context,
	id string,
	role string,
) error {
	version, err := schemaVersion(migrationFiles)
	if err != nil {
		return fmt.Errorf("record instance %s: %w", id, err)
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO instances (id, role, schema_version) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET seen_at = now(), role = excluded.role, schema_version = excluded.schema_version`, id, role, version)
	if err != nil {
		return fmt.Errorf("record instance %s: %w", id, err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM instances WHERE seen_at < now() - interval '1 day'`); err != nil {
		return fmt.Errorf("forget the instances gone: %w", err)
	}
	return nil
}

// Leave forgets the instance id, which stops.
func (db *DB) Leave(
	ctx context.Context,
	id string,
) error {
	if _, err := db.pool.Exec(ctx, `DELETE FROM instances WHERE id = $1`, id); err != nil {
		return fmt.Errorf("forget instance %s: %w", id, err)
	}
	return nil
}
