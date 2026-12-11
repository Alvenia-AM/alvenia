// SPDX-License-Identifier: EUPL-1.2

// Package server assembles every HTTP surface of the binary over one database.
package server

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/api"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/live"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/seal"
	"github.com/alvenia-am/alvenia/internal/web"
)

// Server is every HTTP surface of the binary, plus the relay of live updates it runs in the background.
type Server struct {
	http.Handler
	stopped chan struct{}
}

// Wait returns once the relay of live updates has stopped, which the end of New's ctx triggers.
func (s *Server) Wait() {
	<-s.stopped
}

// New serves the repositories, the administration API, the web interface and the health check.
// keys open the values sealed at rest; client fetches from proxy remotes.
// The live updates of the pages are relayed until ctx ends.
func New(
	ctx context.Context,
	pool *pgxpool.Pool,
	keys *seal.Keyring,
	client *http.Client,
	logger *slog.Logger,
	storage admin.Storage,
	formats ...core.Format,
) (*Server, error) {
	db := meta.New(pool, keys)
	authn := auth.New(pool, keys)
	svc := core.NewService(db, authn, client, logger, formats...)
	svc.UploadCeiling = storage.MaxUpload
	adm := admin.New(db, authn, svc, storage)
	hub := live.NewHub()
	ui, err := web.New(db, authn, hub, logger, svc.Groups)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(formats))
	for i, f := range formats {
		names[i] = f.Name()
	}
	sort.Strings(names)
	adminPages, err := web.NewAdmin(ui, adm, names)
	if err != nil {
		return nil, err
	}
	account, err := web.NewAccount(ui, adm)
	if err != nil {
		return nil, err
	}
	rest, err := api.New(db, authn, adm, logger)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle(core.RoutePrefix, svc.Router())
	mux.Handle(api.Prefix, rest.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/", ui.Handler(adminPages, account))
	for _, f := range svc.Formats() {
		if fronted, ok := f.(core.Fronted); ok {
			// In order, so a pattern two formats claim fails the same way at every start.
			routes := fronted.Front(svc)
			for _, pattern := range slices.Sorted(maps.Keys(routes)) {
				mux.Handle(pattern, routes[pattern])
			}
		}
	}
	// Started last, so a construction error leaves no goroutine behind.
	s := &Server{Handler: mux, stopped: make(chan struct{})}
	go func() {
		defer close(s.stopped)
		live.Listen(ctx, pool, hub, logger)
	}()
	return s, nil
}
