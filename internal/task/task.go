// SPDX-License-Identifier: EUPL-1.2

// Package task runs the background work of the worker role.
//
// Each pass applies the cleanup policy of every repository (assets unused for
// its cleanup_unused_days), ends the uploads idle for UploadIdle, then purges
// the blobs no asset nor upload references anymore, then the expired tokens
// and web sessions, then renews the keys past their age. The order matters:
// the assets and uploads gone leave orphan blobs the same pass reclaims.
//
// A blob is purged once it has not been written for a grace period, its content
// deleted before its record, under a lock on its digest that an upload of the
// same content also takes to reserve the blob and to record its asset: an
// asset never points at content the purge deleted (see meta.PurgeOrphanBlobs).
package task

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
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
	// UploadIdle ends the uploads in chunks that received nothing for this long.
	UploadIdle time.Duration
	// started is when the running pass began, zero between passes; succeeded is when the last pass ended without
	// error; interval is the one Run waits between passes. Unix nanoseconds and a duration, written by Run and
	// read by Healthy from the health endpoint.
	started   atomic.Int64
	succeeded atomic.Int64
	interval  atomic.Int64
}

// Healthy reports whether the loop is alive at now: a pass succeeded, or the running one began, less than two
// of Run's intervals and a minute ago. A pass that hangs, or that keeps failing, makes the worker unhealthy.
func (w *Worker) Healthy(
	now time.Time,
) bool {
	window := 2*w.interval.Load() + time.Minute.Nanoseconds()
	latest := max(w.started.Load(), w.succeeded.Load())
	return latest != 0 && now.UnixNano()-latest < window
}

// New builds a worker with a one-hour grace that renews keys once a year and ends uploads idle for a week, as
// Docker Distribution does by default.
func New(
	db *meta.DB,
	authn *auth.Service,
	logger *slog.Logger,
) *Worker {
	return &Worker{db: db, auth: authn, logger: logger, Grace: time.Hour, KeyMaxAge: 365 * 24 * time.Hour, UploadIdle: 7 * 24 * time.Hour}
}

// Report counts what one pass deleted and renewed.
type Report struct {
	Assets  int64
	Uploads int64
	Blobs   int
	Tokens  int64
	Keys    meta.KeyRotation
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
	if rep.Uploads, err = w.db.ExpireUploadSessions(ctx, w.UploadIdle); err != nil {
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
	n, err := w.db.PurgeOrphanBlobs(ctx, rec.ID, w.Grace, func(d blob.Digest) error {
		return store.Delete(ctx, d)
	})
	if err != nil {
		return n, fmt.Errorf("purge blob store %s: %w", rec.Name, err)
	}
	return n, nil
}

// Run runs a pass at once, then every interval until ctx is done; a failed pass is logged and retried.
func (w *Worker) Run(
	ctx context.Context,
	interval time.Duration,
) {
	w.interval.Store(interval.Nanoseconds())
	for {
		w.started.Store(time.Now().UnixNano())
		rep, err := w.RunOnce(ctx)
		if err != nil {
			w.logger.Error("cleanup pass failed", "error", err)
		} else {
			w.succeeded.Store(time.Now().UnixNano())
			w.logger.Info("cleanup pass done", "assets", rep.Assets, "uploads", rep.Uploads, "blobs", rep.Blobs, "tokens", rep.Tokens,
				"keys_rewrapped", rep.Keys.Rewrapped, "organization_keys_renewed", rep.Keys.OrgKeys, "deks_renewed", rep.Keys.DEKs)
		}
		// Cleared once the success is recorded, so a long pass never shows, even briefly, as no pass at all.
		w.started.Store(0)
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}
