// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
)

func TestMigrateAppliesEachMigrationOnce(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	first, err := Migrate(ctx, pool, sealtest.Keyring(t))
	if err != nil {
		t.Fatal(err)
	}
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range all {
		names = append(names, m.name)
	}
	if len(names) == 0 || !slices.Equal(first, names) {
		t.Errorf("first run applied %v, want every migration in order: %v", first, names)
	}
	second, err := Migrate(ctx, pool, sealtest.Keyring(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Errorf("second run applied %v, want nothing", second)
	}
}

func TestConcurrentMigrationsApplyOnce(t *testing.T) {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	var wg sync.WaitGroup
	results := make([][]string, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() {
			results[i], errs[i] = Migrate(context.Background(), pool, keys)
		})
	}
	wg.Wait()
	total := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		total += len(results[i])
	}
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	if total != len(all) {
		t.Errorf("4 concurrent runs applied %d migrations in total, want each of the %d once", total, len(all))
	}
}

func TestAGoStepMarkerNeedsItsStepAndAppearsOnce(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	for name, sql := range map[string]string{
		"a marker without a step":   "SELECT 1;\n" + goStepMarker + "\nSELECT 2;",
		"a step marked twice":       "SELECT 1;\n" + goStepMarker + "\nSELECT 2;\n" + goStepMarker + "\nSELECT 3;",
		"a step without its marker": "SELECT 1;",
	} {
		version := "0001"
		if name != "a marker without a step" {
			version = "0007"
		}
		fsys := fstest.MapFS{"migrations/" + version + "_x.sql": {Data: []byte(sql)}}
		if _, err := migrate(ctx, pool, fsys, sealtest.Keyring(t)); err == nil {
			t.Errorf("%s is applied", name)
		}
	}
}

func TestAFailedMigrationLeavesNoTrace(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	fsys := fstest.MapFS{
		"migrations/0001_ok.sql":     {Data: []byte("CREATE TABLE a (id int)")},
		"migrations/0002_broken.sql": {Data: []byte("CREATE TABLE b (id int); SELECT * FROM missing")},
	}
	applied, err := migrate(ctx, pool, fsys, sealtest.Keyring(t))
	if err == nil {
		t.Fatal("broken migration reported no error")
	}
	if !slices.Equal(applied, []string{"0001_ok.sql"}) {
		t.Errorf("applied %v, want only 0001_ok.sql", applied)
	}
	if exists(t, pool, "b") {
		t.Error("table b of the failed migration was kept")
	}
	var recorded int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_migrations WHERE version = 2").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Error("failed migration 2 is recorded as applied")
	}
}

// twoPhases has two pre-migrations, the instances table among them, and one post-migration removing what the
// first pre-migration created.
var twoPhases = fstest.MapFS{
	"migrations/0001_old.sql":       {Data: []byte("CREATE TABLE old (id int)")},
	"migrations/0002_instances.sql": {Data: []byte("CREATE TABLE instances (id text PRIMARY KEY, role text, schema_version integer, seen_at timestamptz NOT NULL DEFAULT now())")},
	"migrations/post/README.md":     {Data: []byte("not a migration")},
	"migrations/post/0002_drop.sql": {Data: []byte("DROP TABLE old")},
}

func TestPostMigrationsWaitForEveryPreMigrationThenApplyOnce(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	keys := sealtest.Keyring(t)
	onlyFirst := fstest.MapFS{"migrations/0001_old.sql": twoPhases["migrations/0001_old.sql"]}
	if _, err := migrate(ctx, pool, onlyFirst, keys); err != nil {
		t.Fatal(err)
	}
	if applied, err := migratePost(ctx, pool, twoPhases, keys); !errors.Is(err, ErrNotReady) || len(applied) != 0 || !strings.Contains(err.Error(), "0002_instances.sql") {
		t.Fatalf("post with 0002 missing = %v, %v; want ErrNotReady naming it", applied, err)
	}
	if _, err := migrate(ctx, pool, twoPhases, keys); err != nil {
		t.Fatal(err)
	}
	if applied, err := migratePost(ctx, pool, twoPhases, keys); err != nil || !slices.Equal(applied, []string{"0002_drop.sql"}) || exists(t, pool, "old") {
		t.Fatalf("post = %v, %v; want 0002_drop.sql applied and old gone", applied, err)
	}
	if applied, err := migratePost(ctx, pool, twoPhases, keys); err != nil || len(applied) != 0 {
		t.Errorf("a second post = %v, %v; want nothing", applied, err)
	}
	// The same number in both phases: each recorded in its own table.
	if applied, err := migrate(ctx, pool, twoPhases, keys); err != nil || len(applied) != 0 {
		t.Errorf("pre after post = %v, %v; want nothing", applied, err)
	}
}

func TestPostMigrationsWaitUntilNoOlderInstanceRuns(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	keys := sealtest.Keyring(t)
	if _, err := migrate(ctx, pool, twoPhases, keys); err != nil {
		t.Fatal(err)
	}
	instance := func(id string, version int, seen string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO instances (id, role, schema_version, seen_at) VALUES ($1, 'serve', $2, now() - $3::interval)
			ON CONFLICT (id) DO UPDATE SET schema_version = excluded.schema_version, seen_at = excluded.seen_at`, id, version, seen); err != nil {
			t.Fatal(err)
		}
	}
	instance("current", 2, "0 seconds")
	instance("gone", 1, "5 minutes")
	instance("older", 1, "20 seconds")
	nothingPending := fstest.MapFS{
		"migrations/0001_old.sql":       twoPhases["migrations/0001_old.sql"],
		"migrations/0002_instances.sql": twoPhases["migrations/0002_instances.sql"],
		"migrations/post/README.md":     twoPhases["migrations/post/README.md"],
	}
	if applied, err := migratePost(ctx, pool, nothingPending, keys); err != nil || len(applied) != 0 {
		t.Errorf("post with nothing pending and an older instance = %v, %v; want nothing, no refusal", applied, err)
	}
	if _, err := migratePost(ctx, pool, twoPhases, keys); !errors.Is(err, ErrNotReady) || !strings.Contains(err.Error(), "serve older (schema 1)") || strings.Contains(err.Error(), "gone") {
		t.Fatalf("post with an older instance seen 20 s ago = %v; want ErrNotReady naming it alone", err)
	}
	if !exists(t, pool, "old") {
		t.Error("the refused post-migration ran")
	}
	instance("older", 2, "0 seconds")
	if applied, err := migratePost(ctx, pool, twoPhases, keys); err != nil || len(applied) != 1 {
		t.Errorf("post once every running instance reads schema 2 = %v, %v; want it applied", applied, err)
	}
}

func TestPostMigrationsRefuseWhenTheRunningInstancesCannotBeRead(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	keys := sealtest.Keyring(t)
	noInstances := fstest.MapFS{
		"migrations/0001_old.sql":       twoPhases["migrations/0001_old.sql"],
		"migrations/post/0001_drop.sql": {Data: []byte("DROP TABLE old")},
	}
	if _, err := migrate(ctx, pool, noInstances, keys); err != nil {
		t.Fatal(err)
	}
	if _, err := migratePost(ctx, pool, noInstances, keys); err == nil || !exists(t, pool, "old") {
		t.Errorf("post without a readable instances table = %v, old kept %v; want an error and nothing dropped", err, exists(t, pool, "old"))
	}
}

func TestAFailedPostMigrationLeavesNoTrace(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	keys := sealtest.Keyring(t)
	broken := fstest.MapFS{
		"migrations/0001_old.sql":       twoPhases["migrations/0001_old.sql"],
		"migrations/0002_instances.sql": twoPhases["migrations/0002_instances.sql"],
		"migrations/post/0002_drop.sql": {Data: []byte("DROP TABLE old; SELECT * FROM missing")},
	}
	if _, err := migrate(ctx, pool, broken, keys); err != nil {
		t.Fatal(err)
	}
	if _, err := migratePost(ctx, pool, broken, keys); err == nil {
		t.Fatal("a broken post-migration reported no error")
	}
	var recorded int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM schema_post_migrations").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if !exists(t, pool, "old") || recorded != 0 {
		t.Errorf("the failed post-migration dropped old (%v) or was recorded (%d)", !exists(t, pool, "old"), recorded)
	}
}

func TestEachInstanceTellsTheSchemaItReadsUntilItLeaves(t *testing.T) {
	db, _, _ := newDB(t)
	ctx := context.Background()
	version, err := schemaVersion(migrationFiles)
	if err != nil || version != 18 {
		t.Errorf("the binary's schema = %d, %v; want 18, its newest pre-migration", version, err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO instances (id, role, schema_version, seen_at) VALUES ('long-gone', 'worker', 1, now() - interval '2 days')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Heartbeat(ctx, "host-1", "serve"); err != nil {
		t.Fatal(err)
	}
	if err := db.Heartbeat(ctx, "host-1", "serve"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	rows, err := db.pool.Query(ctx, `SELECT id || ':' || schema_version FROM instances ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(ids, []string{"host-1:" + strconv.Itoa(version)}) {
		t.Errorf("instances after two beats = %v, %v; want host-1 once, the long-gone one forgotten", ids, err)
	}
	if err := db.Leave(ctx, "host-1"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM instances`).Scan(&left); err != nil || left != 0 {
		t.Errorf("instances after leaving = %d, %v; want none", left, err)
	}
}

func TestAnUnreadableSchemaVersionIsAnError(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"no pre-migration":     {"migrations/README.md": {}},
		"a misnamed one":       {"migrations/init.sql": {}},
		"no migrations folder": {},
	}
	for name, fsys := range cases {
		if version, err := schemaVersion(fsys); err == nil {
			t.Errorf("%s: schema %d, want an error", name, version)
		}
	}
}

func TestAMisnamedMigrationStopsThePostPhase(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"pre":  {"migrations/init.sql": {}, "migrations/post/0001_a.sql": {}},
		"post": {"migrations/0001_a.sql": {}, "migrations/post/drop.sql": {}},
	}
	for name, fsys := range cases {
		// Refused before the database is reached: no pool is needed.
		if _, err := migratePost(context.Background(), nil, fsys, nil); err == nil {
			t.Errorf("a misnamed %s-migration was accepted", name)
		}
	}
}

func TestAnUnreachableDatabaseFailsEveryPhaseAndHeartbeat(t *testing.T) {
	db, _, _ := newDB(t)
	db.pool.Close()
	ctx := context.Background()
	if _, err := migrate(ctx, db.pool, twoPhases, nil); err == nil {
		t.Error("pre-migrations on a closed pool reported no error")
	}
	if _, err := migratePost(ctx, db.pool, twoPhases, nil); err == nil {
		t.Error("post-migrations on a closed pool reported no error")
	}
	if err := db.Heartbeat(ctx, "host-1", "serve"); err == nil {
		t.Error("a heartbeat on a closed pool reported no error")
	}
	if err := db.Leave(ctx, "host-1"); err == nil {
		t.Error("leaving on a closed pool reported no error")
	}
}

func TestSchemaRejectsInconsistentRepositories(t *testing.T) {
	pool := metatest.Pool(t)
	ctx := context.Background()
	if _, err := Migrate(ctx, pool, sealtest.Keyring(t)); err != nil {
		t.Fatal(err)
	}
	// The sealed values are not opened here: placeholders keep the row valid.
	if _, err := pool.Exec(ctx, `INSERT INTO blob_stores (organization_id, name, type, dek, config_sealed)
		SELECT id, 'default', 'file', '\x00', '\x00' FROM organizations WHERE slug = 'default'`); err != nil {
		t.Fatal(err)
	}
	// Every row names the default organization, so only the inconsistency under test can refuse it.
	const org = `(SELECT id FROM organizations WHERE slug = 'default')`
	rejected := map[string]string{
		"group with a blob store":    `INSERT INTO repositories (organization_id, name, format, type, blob_store_id) VALUES (` + org + `, 'g', 'raw', 'group', 1)`,
		"proxy with an upload limit": `INSERT INTO repositories (organization_id, name, format, type, blob_store_id, remote_url, max_upload_bytes) VALUES (` + org + `, 'p', 'raw', 'proxy', 1, 'https://example.org/', 1024)`,
		"a limit of zero":            `INSERT INTO repositories (organization_id, name, format, type, blob_store_id, max_upload_bytes) VALUES (` + org + `, 'h', 'raw', 'hosted', 1, 0)`,
		"hosted without blob store":  `INSERT INTO repositories (organization_id, name, format, type) VALUES (` + org + `, 'h', 'raw', 'hosted')`,
		"proxy without remote":       `INSERT INTO repositories (organization_id, name, format, type, blob_store_id) VALUES (` + org + `, 'p', 'raw', 'proxy', 1)`,
		"hosted with a remote":       `INSERT INTO repositories (organization_id, name, format, type, blob_store_id, remote_url) VALUES (` + org + `, 'h', 'raw', 'hosted', 1, 'https://x')`,
		"no organization":            `INSERT INTO repositories (name, format, type) VALUES ('orphan', 'raw', 'group')`,
	}
	for name, sql := range rejected {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	accepted := []string{
		`INSERT INTO repositories (organization_id, name, format, type, blob_store_id) VALUES (` + org + `, 'hosted', 'raw', 'hosted', 1)`,
		`INSERT INTO repositories (organization_id, name, format, type, blob_store_id, remote_url) VALUES (` + org + `, 'proxy', 'raw', 'proxy', 1, 'https://x')`,
		`INSERT INTO repositories (organization_id, name, format, type) VALUES (` + org + `, 'group', 'raw', 'group')`,
	}
	for _, sql := range accepted {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
}

func TestLoadMigrationsRejectsBadNames(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"no version":        {"migrations/init.sql": {}},
		"zero version":      {"migrations/0000_init.sql": {}},
		"not sql":           {"migrations/0001_init.txt": {}},
		"duplicate version": {"migrations/0001_a.sql": {}, "migrations/1_b.sql": {}},
	}
	for name, fsys := range cases {
		if _, err := loadMigrations(fsys); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestLoadMigrationsOrdersByVersionNotName(t *testing.T) {
	migrations, err := loadMigrations(fstest.MapFS{
		"migrations/10_c.sql": {},
		"migrations/2_b.sql":  {},
		"migrations/1_a.sql":  {},
	})
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for _, m := range migrations {
		versions = append(versions, m.version)
	}
	if !slices.Equal(versions, []int{1, 2, 10}) {
		t.Errorf("versions %v, want [1 2 10]", versions)
	}
}

func exists(
	t *testing.T,
	pool *pgxpool.Pool,
	table string,
) bool {
	t.Helper()
	var found bool
	err := pool.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&found)
	if err != nil {
		t.Fatal(err)
	}
	return found
}
