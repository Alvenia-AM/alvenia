// SPDX-License-Identifier: EUPL-1.2

// Package config reads the settings of the alvenia binary from its environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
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
	// ProxyAllowNetworks are the internal networks the proxy may reach, such as a remote on the company
	// network; every other loopback, private or link-local address is refused.
	ProxyAllowNetworks []netip.Prefix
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
	if v := getenv("ALVENIA_PROXY_ALLOW_NETWORKS"); v != "" {
		for _, s := range strings.Split(v, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(s))
			if err != nil {
				return Config{}, fmt.Errorf("ALVENIA_PROXY_ALLOW_NETWORKS %q must list networks such as 10.0.0.0/8: %w", v, err)
			}
			cfg.ProxyAllowNetworks = append(cfg.ProxyAllowNetworks, p.Masked())
		}
	}
	return cfg, nil
}
