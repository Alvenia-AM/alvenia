// SPDX-License-Identifier: EUPL-1.2

// Package task runs the background work of the worker role.
//
// Each pass applies the cleanup policy of every repository (assets unused for
// its cleanup_unused_days), then purges the blobs no asset references anymore,
// then the expired tokens and web sessions, then renews the keys past their
// age. The order matters: assets deleted by the policy leave orphan blobs the
// same pass reclaims.
//
// A blob is forgotten in the database before its bytes are deleted, and only
// once it has not been written for a grace period, which spares a blob an
// upload is in the middle of referencing. The guarantee is not absolute: an
// upload of the very content of an orphan blob, landing in the instant between
// the purge's check and its deletion, would point at deleted bytes.
package task

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Worker runs the cleanup passes.
type Worker struct {
	db     *meta.DB
	auth   *auth.Service
	logger *slog.Logger
	// Grace spares the blobs written more recently than this.
	Grace time.Duration
	// KeyMaxAge is the age past which a pass renews an organization key or a DEK.
	KeyMaxAge time.Duration
}

// New builds a worker with a one-hour grace that renews keys once a year.
func New(
	db *meta.DB,
	authn *auth.Service,
	logger *slog.Logger,
) *Worker {
	return &Worker{db: db, auth: authn, logger: logger, Grace: time.Hour, KeyMaxAge: 365 * 24 * time.Hour}
}

// Report counts what one pass deleted and renewed.
type Report struct {
	Assets int64
	Blobs  int
	Tokens int64
	Keys   meta.KeyRotation
}

// RunOnce runs one pass.
func (w *Worker) RunOnce(
	ctx context.Context,
) (Report, error) {
	var rep Report
	var err error
	if rep.Assets, err = w.db.DeleteUnusedAssets(ctx); err != nil {
		return rep, err
	}
	stores, err := w.db.BlobStores(ctx)
	if err != nil {
		return rep, err
	}
	for _, rec := range stores {
		n, err := w.purge(ctx, rec)
		rep.Blobs += n
		if err != nil {
			return rep, err
		}
	}
	if rep.Tokens, err = w.auth.PurgeExpiredTokens(ctx); err != nil {
		return rep, err
	}
	// The names are indexed again only on demand: a new index key is the operator's to add.
	rep.Keys, err = w.db.RotateKeys(ctx, meta.KeyRenewal{MaxAge: w.KeyMaxAge})
	return rep, err
}

func (w *Worker) purge(
	ctx context.Context,
	rec meta.BlobStore,
) (int, error) {
	store, err := blob.Open(rec.Type, rec.Config)
	if err != nil {
		return 0, fmt.Errorf("open blob store %s: %w", rec.Name, err)
	}
	digests, err := w.db.PurgeOrphanBlobs(ctx, rec.ID, w.Grace)
	if err != nil {
		return 0, err
	}
	for i, d := range digests {
		if err := store.Delete(ctx, d); err != nil {
			return i, fmt.Errorf("delete blob %s from %s: %w", d, rec.Name, err)
		}
	}
	return len(digests), nil
}

// Run runs a pass at once, then every interval until ctx is done; a failed pass is logged and retried.
func (w *Worker) Run(
	ctx context.Context,
	interval time.Duration,
) {
	for {
		rep, err := w.RunOnce(ctx)
		if err != nil {
			w.logger.Error("cleanup pass failed", "error", err)
		} else {
			w.logger.Info("cleanup pass done", "assets", rep.Assets, "blobs", rep.Blobs, "tokens", rep.Tokens,
				"keys_rewrapped", rep.Keys.Rewrapped, "organization_keys_renewed", rep.Keys.OrgKeys, "deks_renewed", rep.Keys.DEKs)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
