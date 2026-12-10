// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"log/slog"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// rotateKeys moves every key under the newest master key, renews every organization key and DEK at once, and
// indexes the user names again under the newest index key; the older key files can then be archived.
func rotateKeys(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	r, err := meta.New(pool, keys).RotateKeys(ctx, meta.KeyRenewal{MaxAge: 0, Reindex: true})
	if err != nil {
		return err
	}
	logger.Info("keys rotated", "kek_id", keys.Current(), "index_id", keys.CurrentIndex(), "keys_rewrapped", r.Rewrapped,
		"organization_keys_renewed", r.OrgKeys, "deks_renewed", r.DEKs, "names_reindexed", r.Reindexed)
	return nil
}

// keyStatus reports which keys the database uses, which key files no longer serve, and how many keys are due.
func keyStatus(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	s, err := meta.New(pool, keys).KeyStatus(ctx, cfg.KeyMaxAge)
	if err != nil {
		return err
	}
	logger.Info("key status", "keys_by_kek", s.WrappedBy, "names_by_index_key", s.IndexedBy,
		"unused_keks", unused(keys.IDs(), keys.Current(), s.WrappedBy),
		"unused_index_keys", unused(keys.IndexIDs(), keys.CurrentIndex(), s.IndexedBy),
		"organization_keys_due", s.DueOrgKeys, "deks_due", s.DueDEKs, "max_age", cfg.KeyMaxAge.String())
	return nil
}

// unused lists the ids of the older key files that no key or name in the database depends on: they can leave
// the instances, archived as long as the backups that need them are kept.
func unused(
	ids []int32,
	current int32,
	inUse map[int32]int,
) []int32 {
	var free []int32
	for _, id := range ids {
		if id != current && inUse[id] == 0 {
			free = append(free, id)
		}
	}
	return free
}
