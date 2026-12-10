// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"crypto/rand"
	"log/slog"
	"os"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// announce records this instance as role every interval until ctx ends, then forgets it, so migrate --post
// knows which schema the running instances read. A failed record is logged, never fatal: it only delays a
// post-migration.
func announce(
	ctx context.Context,
	db *meta.DB,
	role string,
	interval time.Duration,
	logger *slog.Logger,
) {
	host, _ := os.Hostname()
	id := host + "-" + rand.Text()[:8]
	beat := func() {
		if err := db.Heartbeat(ctx, id, role); err != nil && ctx.Err() == nil {
			logger.Warn("instance heartbeat failed", "error", err)
		}
	}
	beat()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			leave, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if err := db.Leave(leave, id); err != nil {
				logger.Warn("instance not forgotten", "error", err)
			}
			cancel()
			return
		case <-ticker.C:
			beat()
		}
	}
}
