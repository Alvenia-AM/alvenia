// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func migrateDatabase(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer pool.Close()
	applied, err := meta.Migrate(ctx, pool)
	for _, name := range applied {
		logger.Info("migration applied", "migration", name)
	}
	if err != nil {
		return err
	}
	logger.Info("database up to date", "applied", len(applied))
	return nil
}
