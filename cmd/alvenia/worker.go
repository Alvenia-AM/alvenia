// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/task"
)

// work runs the cleanup passes until ctx is done.
func work(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer pool.Close()
	task.New(meta.New(pool), auth.New(pool), logger).Run(ctx, cfg.WorkerInterval)
	return nil
}
