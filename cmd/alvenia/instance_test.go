// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// announced runs announce for db until the returned stop is called; stop waits for it to return.
func announced(
	db *meta.DB,
	interval time.Duration,
	logger *slog.Logger,
) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		announce(ctx, db, "serve", interval, logger)
		close(done)
	}()
	return func() {
		cancel()
		<-done
	}
}

func TestAnInstanceRefreshesItsRecordUntilItStops(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	pool, err := pgxpool.New(context.Background(), getenv("ALVENIA_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	seen := func() time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(context.Background(), "SELECT coalesce(max(seen_at), 'epoch') FROM instances").Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	stop := announced(meta.New(pool, nil), 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var first time.Time
	for deadline := time.Now().Add(5 * time.Second); first.IsZero() || first.Equal(time.Unix(0, 0)); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the instance never recorded itself")
		}
		first = seen()
	}
	// A record that stops moving reads as an instance gone: migrate --post would run under it.
	for deadline := time.Now().Add(5 * time.Second); !seen().After(first); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the running instance never refreshed its record")
		}
	}
	stop()
	if n := instances(t, getenv); n != 0 {
		t.Errorf("stopped instance left %d records, want none", n)
	}
}

func TestAnInstanceWithoutItsDatabaseKeepsRunningAndSaysSo(t *testing.T) {
	getenv := databaseEnv(t)
	pool, err := pgxpool.New(context.Background(), getenv("ALVENIA_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	var logs bytes.Buffer
	stop := announced(meta.New(pool, nil), 10*time.Millisecond, slog.New(slog.NewTextHandler(&logs, nil)))
	time.Sleep(50 * time.Millisecond)
	stop()
	for _, want := range []string{"instance heartbeat failed", "instance not forgotten"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("logs = %s, want %q", logs.String(), want)
		}
	}
}
