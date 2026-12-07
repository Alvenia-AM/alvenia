// SPDX-License-Identifier: EUPL-1.2

// Package config reads the settings of the alvenia binary from its environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"time"
)

// Config is the configuration shared by every command of the binary.
type Config struct {
	// Listen is the address the HTTP server binds, host:port.
	Listen string
	// DatabaseURL is the PostgreSQL connection string of the metadata.
	DatabaseURL string
	// WorkerInterval separates two cleanup passes of the worker.
	WorkerInterval time.Duration
}

const defaultListen = ":8081"

// Load reads the configuration through getenv, os.Getenv in production.
func Load(
	getenv func(string) string,
) (Config, error) {
	cfg := Config{Listen: defaultListen, WorkerInterval: time.Hour}
	if v := getenv("ALVENIA_WORKER_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("ALVENIA_WORKER_INTERVAL %q must be a positive duration such as 30m", v)
		}
		cfg.WorkerInterval = d
	}
	if v := getenv("ALVENIA_LISTEN"); v != "" {
		cfg.Listen = v
	}
	cfg.DatabaseURL = getenv("ALVENIA_DATABASE_URL")
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("ALVENIA_DATABASE_URL is required")
	}
	if _, _, err := net.SplitHostPort(cfg.Listen); err != nil {
		return Config{}, fmt.Errorf("ALVENIA_LISTEN %q: %w", cfg.Listen, err)
	}
	return cfg, nil
}
