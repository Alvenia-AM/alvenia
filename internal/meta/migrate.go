// SPDX-License-Identifier: EUPL-1.2

// Package meta holds the metadata of repositories, components and assets in PostgreSQL.
package meta

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// The pre-migrations, applied before a rollout, and the post-migrations, applied once no instance of an older
// version runs; post/README.md tells how to write each.
//
//go:embed migrations/*.sql migrations/post
var migrationFiles embed.FS

const (
	preDir  = "migrations"
	postDir = "migrations/post"
)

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
	return loadDir(fsys, preDir)
}

// loadDir reads the migrations of dir by version; its folders and its README.md are not migrations.
func loadDir(
	fsys fs.FS,
	dir string,
) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	migrations := make([]migration, 0, len(entries))
	seen := map[int]string{}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "README.md" {
			continue
		}
		prefix, _, ok := strings.Cut(e.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version <= 0 || !strings.HasSuffix(e.Name(), ".sql") {
			return nil, fmt.Errorf("migration %s: name must be <positive version>_<label>.sql", e.Name())
		}
		if other, dup := seen[version]; dup {
			return nil, fmt.Errorf("migrations %s and %s share version %d", other, e.Name(), version)
		}
		seen[version] = e.Name()
		sql, err := fs.ReadFile(fsys, dir+"/"+e.Name())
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

// phase is one kind of migration: the table recording those applied, and the Go steps some of them run.
type phase struct {
	table string
	steps map[int]func(context.Context, pgx.Tx, *seal.Keyring) error
}

var (
	prePhase  = phase{table: "schema_migrations", steps: goSteps}
	postPhase = phase{table: "schema_post_migrations"}
)

// ErrNotReady refuses the post-migrations while a pre-migration is missing or an older instance still runs.
var ErrNotReady = errors.New("not ready for the post-migrations")

// HeartbeatEvery spaces the records of a running instance; it counts as gone after three missed beats.
const (
	HeartbeatEvery = 30 * time.Second
	instanceAlive  = 3 * HeartbeatEvery
)

// Migrate applies the pre-migrations the database lacks, each in its own transaction, and returns the names of
// those it applied; keys seal the values a migration moves from clear to sealed.
func Migrate(
	ctx context.Context,
	pool *pgxpool.Pool,
	keys *seal.Keyring,
) ([]string, error) {
	return migrate(ctx, pool, migrationFiles, keys)
}

// MigratePost applies the post-migrations the database lacks, once every pre-migration is applied and no
// instance of an older version runs; it refuses with ErrNotReady otherwise.
func MigratePost(
	ctx context.Context,
	pool *pgxpool.Pool,
	keys *seal.Keyring,
) ([]string, error) {
	return migratePost(ctx, pool, migrationFiles, keys)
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
	return runPhase(ctx, pool, keys, prePhase, migrations, nil)
}

func migratePost(
	ctx context.Context,
	pool *pgxpool.Pool,
	fsys fs.FS,
	keys *seal.Keyring,
) ([]string, error) {
	pre, err := loadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	post, err := loadDir(fsys, postDir)
	if err != nil {
		return nil, err
	}
	return runPhase(ctx, pool, keys, postPhase, post, func(conn *pgxpool.Conn, pending []migration) error {
		return readyForPost(ctx, conn, pre, pending)
	})
}

// readyForPost checks that every pre-migration is applied and, when post-migrations are pending, that no
// instance reading an older schema has been seen within instanceAlive.
func readyForPost(
	ctx context.Context,
	conn *pgxpool.Conn,
	pre []migration,
	pending []migration,
) error {
	done, err := appliedVersions(ctx, conn, prePhase.table)
	if err != nil {
		return err
	}
	var missing []string
	for _, m := range pre {
		if !done[m.version] {
			missing = append(missing, m.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("pre-migrations not applied yet, run migrate first: %s: %w", strings.Join(missing, ", "), ErrNotReady)
	}
	if len(pending) == 0 || len(pre) == 0 {
		return nil
	}
	rows, err := conn.Query(ctx, `SELECT role || ' ' || id || ' (schema ' || schema_version || ')' FROM instances
		WHERE schema_version < $1 AND seen_at > now() - $2::interval ORDER BY id`, pre[len(pre)-1].version, instanceAlive)
	if err != nil {
		return fmt.Errorf("read the running instances: %w", err)
	}
	older, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the running instances: %w", err)
	}
	if len(older) > 0 {
		return fmt.Errorf("instances of an older version still run, finish the rollout first: %s: %w", strings.Join(older, ", "), ErrNotReady)
	}
	return nil
}

// runPhase applies the migrations of p the database lacks, under the migration lock; ready, when given, must
// allow the run first, knowing which are pending.
func runPhase(
	ctx context.Context,
	pool *pgxpool.Pool,
	keys *seal.Keyring,
	p phase,
	migrations []migration,
	ready func(*pgxpool.Conn, []migration) error,
) ([]string, error) {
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
	done, err := appliedVersions(ctx, conn, p.table)
	if err != nil {
		return nil, err
	}
	var pending []migration
	for _, m := range migrations {
		if !done[m.version] {
			pending = append(pending, m)
		}
	}
	if ready != nil {
		if err := ready(conn, pending); err != nil {
			return nil, err
		}
	}
	var names []string
	for _, m := range pending {
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			return apply(ctx, tx, m, keys, p)
		})
		if err != nil {
			return names, fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		names = append(names, m.name)
	}
	return names, nil
}

// appliedVersions reads the versions table records, creating the table the first time.
func appliedVersions(
	ctx context.Context,
	conn *pgxpool.Conn,
	table string,
) (map[int]bool, error) {
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
		version integer PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("create %s: %w", table, err)
	}
	rows, err := conn.Query(ctx, "SELECT version FROM "+table)
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("read applied migrations: %w", err)
	}
	done := make(map[int]bool, len(applied))
	for _, v := range applied {
		done[v] = true
	}
	return done, nil
}

// apply runs the migration m of the phase p and records it; a Go step runs where its SQL has the marker.
func apply(
	ctx context.Context,
	tx pgx.Tx,
	m migration,
	keys *seal.Keyring,
	p phase,
) error {
	before, after, split := strings.Cut(m.sql, goStepMarker)
	step := p.steps[m.version]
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
	_, err := tx.Exec(ctx, "INSERT INTO "+p.table+" (version) VALUES ($1)", m.version)
	return err
}
