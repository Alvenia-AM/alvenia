// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// openDatabase loads the keys that seal values at rest, then opens the connection pool, which connects at its
// first query; the caller closes it.
func openDatabase(
	ctx context.Context,
	cfg config.Config,
) (*pgxpool.Pool, *seal.Keyring, error) {
	keys, err := seal.Load(cfg.KeysDir)
	if err != nil {
		return nil, nil, fmt.Errorf("keys (ALVENIA_KEYS_DIR): %w", err)
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the database: %w", err)
	}
	return pool, keys, nil
}
