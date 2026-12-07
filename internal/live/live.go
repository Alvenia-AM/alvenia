// SPDX-License-Identifier: EUPL-1.2

// Package live relays the assets saved by any instance to the browser pages watching them.
//
// Saving an asset notifies a PostgreSQL channel of its schema within the same transaction, so a
// notification is sent only once the asset is committed, whichever instance wrote it. Every instance
// runs Listen, which holds one connection out of the pool, LISTENs on the channel and publishes each
// event to its Hub; the hub fans it out in memory to the subscribers of that instance. Several
// instances behind a load balancer therefore all see every upload, without sticky sessions.
//
// Delivery is best effort: a subscriber that does not keep up loses events instead of slowing the
// others, and events sent while the connection is being re-established are lost. A page only uses
// them to refresh itself, so a lost event costs one refresh, never data.
package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// subscriberBuffer is how many events a subscriber may lag behind before it loses some.
const subscriberBuffer = 64

// Hub fans events out to the subscribers of this instance.
type Hub struct {
	mu     sync.Mutex
	subs   map[chan meta.AssetEvent]struct{}
	closed bool
}

// NewHub returns a hub without subscriber.
func NewHub() *Hub {
	return &Hub{subs: map[chan meta.AssetEvent]struct{}{}}
}

// Subscribe returns the events to come, closed when the hub closes, and the function ending the subscription.
func (h *Hub) Subscribe() (<-chan meta.AssetEvent, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan meta.AssetEvent, subscriberBuffer)
	if h.closed {
		close(ch)
		return ch, func() {
			// Nothing to end: a closed hub keeps no subscription.
		}
	}
	h.subs[ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// Publish hands e to every subscriber that has room for it.
func (h *Hub) Publish(
	e meta.AssetEvent,
) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// Close ends every subscription, so the pages reconnect elsewhere, and refuses new ones.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

// Listen publishes the saved assets to hub until ctx ends, then closes hub. A lost connection is
// re-established after a pause that doubles up to 30 seconds.
func Listen(
	ctx context.Context,
	pool *pgxpool.Pool,
	hub *Hub,
	logger *slog.Logger,
) {
	defer hub.Close()
	pause := time.Second
	for {
		started := time.Now()
		err := listenOnce(ctx, pool, hub, logger)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			pause = time.Second
		}
		logger.Warn("live updates interrupted, listening again", "error", err, "in", pause)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, 30*time.Second)
	}
}

// quietCheck is how long a listening connection may stay silent before it is pinged: a connection lost
// without a reset, behind a NAT or a failed-over server, would otherwise wait for TCP to notice.
const quietCheck = time.Minute

func listenOnce(
	ctx context.Context,
	pool *pgxpool.Pool,
	hub *Hub,
	logger *slog.Logger,
) error {
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire a connection: %w", err)
	}
	// Taken out of the pool: a connection still listening must never serve another query.
	conn := pooled.Hijack()
	defer func() {
		closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = conn.Close(closing)
	}()
	if err := meta.ListenAssets(ctx, conn); err != nil {
		return err
	}
	for {
		// pgx keeps the connection, and its LISTEN, when the wait times out.
		wait, cancel := context.WithTimeout(ctx, quietCheck)
		n, err := conn.WaitForNotification(wait)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			if err := pingWithin(ctx, conn, 10*time.Second); err != nil {
				return fmt.Errorf("ping the listening connection: %w", err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("wait for a notification: %w", err)
		}
		var e meta.AssetEvent
		if err := json.Unmarshal([]byte(n.Payload), &e); err != nil {
			// The payload names a user's file: only its size is logged.
			logger.Warn("unreadable live update", "bytes", len(n.Payload), "error", err)
			continue
		}
		hub.Publish(e)
	}
}

func pingWithin(
	ctx context.Context,
	conn *pgx.Conn,
	timeout time.Duration,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return conn.Ping(ctx)
}
