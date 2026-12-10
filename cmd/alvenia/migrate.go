// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"log/slog"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func migrateDatabase(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	applied, err := meta.Migrate(ctx, pool, keys)
	for _, name := range applied {
		logger.Info("migration applied", "migration", name)
	}
	if err != nil {
		return err
	}
	logger.Info("database up to date", "applied", len(applied))
	return nil
}
