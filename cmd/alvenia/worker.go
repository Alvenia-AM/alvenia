// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"log/slog"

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
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	worker := task.New(meta.New(pool, keys), auth.New(pool, keys), logger)
	worker.KeyMaxAge = cfg.KeyMaxAge
	worker.Run(ctx, cfg.WorkerInterval)
	return nil
}
