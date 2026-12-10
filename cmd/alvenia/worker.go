// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/task"
)

// work runs the cleanup passes until ctx is done, and answers /healthz on ALVENIA_LISTEN, so the image's
// health check probes the worker as it probes serve.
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
	// Opened once the database is: until then, a probe is refused at once rather than left waiting.
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	db := meta.New(pool, keys)
	worker := task.New(db, auth.New(pool, keys), logger)
	worker.KeyMaxAge = cfg.KeyMaxAge

	// The passes and the heartbeat stop with the health endpoint too, before the pool closes under them.
	ctx, stop := context.WithCancel(ctx)
	var running sync.WaitGroup
	running.Go(func() {
		worker.Run(ctx, cfg.WorkerInterval)
	})
	running.Go(func() {
		announce(ctx, db, "worker", meta.HeartbeatEvery, logger)
	})
	err = serveOn(ctx, ln, workerHealth(worker), logger)
	stop()
	running.Wait()
	return err
}

// workerHealth answers /healthz: 204 while the worker is healthy, 503 otherwise.
func workerHealth(
	worker *task.Worker,
) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if worker.Healthy(time.Now()) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "no cleanup pass succeeded lately", http.StatusServiceUnavailable)
	})
	return mux
}
