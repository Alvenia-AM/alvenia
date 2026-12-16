// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/meta/metatest"
)

func TestCallsWaitingForTheirTurnLeaveThePoolToTheOneRunning(t *testing.T) {
	cfg, err := pgxpool.ParseConfig(metatest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	// One connection, as a busy pool has none to spare: the running call must still reach the database.
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := &DB{pool: pool}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	running, most := 0, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			err := db.Exclusive(ctx, "pkg", func() error {
				mu.Lock()
				running++
				most = max(most, running)
				mu.Unlock()
				_, err := db.pool.Exec(ctx, `SELECT pg_sleep(0.05)`)
				mu.Lock()
				running--
				mu.Unlock()
				return err
			})
			if err != nil {
				t.Errorf("Exclusive = %v", err)
			}
		})
	}
	wg.Wait()
	if most != 1 {
		t.Errorf("%d calls ran at once for one name, want 1", most)
	}
}

func TestACallWithoutTheDatabaseRunsNothing(t *testing.T) {
	db, _, _ := newDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	if err := db.Exclusive(ctx, "pkg", func() error {
		ran = true
		return nil
	}); err == nil || ran {
		t.Errorf("Exclusive with no database = %v, ran %v; want a failure and nothing run", err, ran)
	}
}
