// SPDX-License-Identifier: EUPL-1.2

package server_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
	"github.com/alvenia-am/alvenia/internal/server"
)

func TestEverySurfaceIsMounted(t *testing.T) {
	env := coretest.New(t)
	env.User = ""
	for path, want := range map[string]int{
		"/healthz":                      http.StatusNoContent,
		"/repository/default/unknown/x": http.StatusNotFound,
		"/api/v1beta/organizations":     http.StatusUnauthorized,
		"/api/v1/organizations":         http.StatusNotFound,
		"/":                             http.StatusOK,
		"/static/htmx.min.js":           http.StatusOK,
		"/static/alvenia.css":           http.StatusOK,
	} {
		if got := env.Do(t, http.MethodGet, path, nil, nil).Status; got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
}

func TestTheLiveUpdatesStopWithTheirContext(t *testing.T) {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	if _, err := meta.Migrate(t.Context(), pool, keys); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	srv, err := server.New(ctx, pool, keys, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), admin.Storage{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		srv.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Wait returned while the context was still live")
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the live updates did not stop with their context")
	}
}
