// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/alpine"
	"github.com/alvenia-am/alvenia/internal/format/apt"
	"github.com/alvenia-am/alvenia/internal/format/cargo"
	"github.com/alvenia-am/alvenia/internal/format/composer"
	"github.com/alvenia-am/alvenia/internal/format/conan"
	"github.com/alvenia-am/alvenia/internal/format/conda"
	"github.com/alvenia-am/alvenia/internal/format/cran"
	"github.com/alvenia-am/alvenia/internal/format/gomod"
	"github.com/alvenia-am/alvenia/internal/format/helm"
	"github.com/alvenia-am/alvenia/internal/format/lfs"
	"github.com/alvenia-am/alvenia/internal/format/maven"
	"github.com/alvenia-am/alvenia/internal/format/npm"
	"github.com/alvenia-am/alvenia/internal/format/nuget"
	"github.com/alvenia-am/alvenia/internal/format/oci"
	"github.com/alvenia-am/alvenia/internal/format/pypi"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/format/rubygems"
	"github.com/alvenia-am/alvenia/internal/format/swift"
	"github.com/alvenia-am/alvenia/internal/format/terraform"
	"github.com/alvenia-am/alvenia/internal/format/yum"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/server"
)

// shutdownTimeout bounds how long an in-flight download may delay a stop.
const shutdownTimeout = 30 * time.Second

func serve(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
) error {
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	return serveListener(ctx, ln, cfg, logger)
}

// serveListener runs serve on an open listener, which it closes.
func serveListener(
	ctx context.Context,
	ln net.Listener,
	cfg config.Config,
	logger *slog.Logger,
) error {
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		_ = ln.Close()
		return err
	}
	defer pool.Close()
	// No overall timeout: a proxied download of several GB is legitimate; stalls are caught per phase.
	client := &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// Refuses the internal addresses a remote could send the proxy to; an HTTP proxy on the company
		// network must be in ALVENIA_PROXY_ALLOW_NETWORKS too.
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
			Control:   core.OutboundControl(cfg.ProxyAllowNetworks),
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}}
	docker, err := oci.New(filepath.Join(os.TempDir(), "alvenia-uploads"))
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("upload directory: %w", err)
	}
	// The live updates end with this context, which a failed HTTP server cancels too, not only a signal.
	live, stopLive := context.WithCancel(ctx)
	storage := admin.Storage{Root: cfg.BlobRoot, FileStores: cfg.FileBlobStores, MaxUpload: cfg.MaxUpload}
	formats := []core.Format{
		raw.Format{},
		maven.Format{},
		npm.Format{},
		docker,
		pypi.Format{},
		helm.Format{},
		gomod.Format{},
		lfs.Format{},
		cran.Format{},
		conda.Format{},
		composer.Format{},
		cargo.Format{},
		nuget.Format{},
		conan.Format{},
		rubygems.Format{},
		apt.Format{},
		yum.Format{},
		terraform.Format{},
		alpine.Format{},
		swift.Format{},
	}
	srv, err := server.New(live, pool, keys, client, logger, storage, formats...)
	if err != nil {
		stopLive()
		_ = ln.Close()
		return err
	}
	gone := make(chan struct{})
	go func() {
		announce(live, meta.New(pool, keys), "serve", meta.HeartbeatEvery, logger)
		close(gone)
	}()
	err = serveOn(ctx, ln, srv, logger)
	stopLive()
	// The pool closes after the live updates and the heartbeat stop using their connection.
	srv.Wait()
	<-gone
	return err
}

// serveOn serves until ctx is cancelled, then drains the open requests.
func serveOn(
	ctx context.Context,
	ln net.Listener,
	handler http.Handler,
	logger *slog.Logger,
) error {
	// No ReadTimeout nor WriteTimeout: an upload or a download of several GB may legitimately last
	// longer than any bound. IdleTimeout only closes keep-alive connections between requests; a client
	// stalling in the middle of a body is bounded by the reverse proxy in front (client_body_timeout).
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() {
		errc <- srv.Serve(ln)
	}()
	logger.Info("listening", "address", ln.Addr().String())

	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
