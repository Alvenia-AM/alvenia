// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/fstest"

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
