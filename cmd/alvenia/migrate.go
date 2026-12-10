// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// migration applies one phase of the migrations and returns the names of those it applied.
type migration func(context.Context, *pgxpool.Pool, *seal.Keyring) ([]string, error)

// migrationPhases are the options of migrate: one of them is always given.
var migrationPhases = map[string]migration{
	"--pre":  meta.Migrate,
	"--post": meta.MigratePost,
}

// migrateDatabase applies the migrations of phase.
func migrateDatabase(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
	phase migration,
) error {
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	applied, err := phase(ctx, pool, keys)
	for _, name := range applied {
		logger.Info("migration applied", "migration", name)
	}
	if err != nil {
		return err
	}
	logger.Info("database up to date", "applied", len(applied))
	return nil
}
