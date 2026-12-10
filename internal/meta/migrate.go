// SPDX-License-Identifier: EUPL-1.2

// Package meta holds the metadata of repositories, components and assets in PostgreSQL.
package meta

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/seal"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationLock is the advisory lock key that serialises instances migrating at the same time.
const migrationLock = 0x616c766e // "alvn"

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations(
	fsys fs.FS,
) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	migrations := make([]migration, 0, len(entries))
	seen := map[int]string{}
	for _, e := range entries {
		prefix, _, ok := strings.Cut(e.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version <= 0 || !strings.HasSuffix(e.Name(), ".sql") {
			return nil, fmt.Errorf("migration %s: name must be <positive version>_<label>.sql", e.Name())
		}
		if other, dup := seen[version]; dup {
			return nil, fmt.Errorf("migrations %s and %s share version %d", other, e.Name(), version)
		}
		seen[version] = e.Name()
		sql, err := fs.ReadFile(fsys, "migrations/"+e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: e.Name(), sql: string(sql)})
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})
	return migrations, nil
}

// Migrate applies the migrations the database lacks, each in its own transaction, and returns the names of
// those it applied; keys seal the values a migration moves from clear to sealed.
func Migrate(
	ctx context.Context,
	pool *pgxpool.Pool,
	keys *seal.Keyring,
) ([]string, error) {
	return migrate(ctx, pool, migrationFiles, keys)
}

func migrate(
	ctx context.Context,
	pool *pgxpool.Pool,
	fsys fs.FS,
	keys *seal.Keyring,
) ([]string, error) {
	migrations, err := loadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Release()
	// A session lock, held on this connection, so two instances starting together migrate one after the other.
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLock); err != nil {
		return nil, fmt.Errorf("lock migrations: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLock)
	}()
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version integer PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("create schema_migrations: %w", err)
	}
	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	done := map[int]bool{}
	for _, v := range applied {
		done[v] = true
	}
	var names []string
	for _, m := range migrations {
		if done[m.version] {
			continue
		}
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return apply(ctx, tx, m, keys)
		})
		if err != nil {
			return names, fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		names = append(names, m.name)
	}
	return names, nil
}

// apply runs the migration m and records it; a Go step runs where its SQL has the marker.
func apply(
	ctx context.Context,
	tx pgx.Tx,
	m migration,
	keys *seal.Keyring,
) error {
	before, after, split := strings.Cut(m.sql, goStepMarker)
	step := goSteps[m.version]
	switch {
	case split && step == nil:
		return fmt.Errorf("migration %s: a Go step marker, but no Go step registered", m.name)
	case !split && step != nil:
		return fmt.Errorf("migration %s: a Go step registered, but no marker", m.name)
	case strings.Contains(after, goStepMarker):
		return fmt.Errorf("migration %s: more than one Go step marker", m.name)
	}
	if _, err := tx.Exec(ctx, before); err != nil {
		return err
	}
	if split {
		if err := step(ctx, tx, keys); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, after); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", m.version)
	return err
}
