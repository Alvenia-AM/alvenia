// SPDX-License-Identifier: EUPL-1.2

// Package config reads the settings of the alvenia binary from its environment.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/bytesize"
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
	// BlobRoot is the directory a file blob store must be created in, the volume of the image.
	BlobRoot string
	// FileBlobStores allows the organizations blob stores of type file, on the server's own disks: true for an
	// installation on its own servers, false for a hosted offer storing everything in S3.
	FileBlobStores bool
	// MaxUpload is the ceiling of every repository's upload limit; zero sets none.
	MaxUpload int64
	// KeysDir holds the master keys (kek-<id>) and the blind index keys (index-<id>) that seal values at rest.
	KeysDir string
	// KeyMaxAge is how long an organization key or a DEK serves before the worker renews it.
	KeyMaxAge time.Duration
}

// DefaultKeyMaxAge renews the organization keys and the DEKs once a year.
const DefaultKeyMaxAge = 365 * 24 * time.Hour

const defaultListen = ":8081"

// DefaultBlobRoot is the volume the image declares for the file blob stores.
const DefaultBlobRoot = "/data/blobs"

// DefaultKeysDir is where the keys are mounted, from a Kubernetes Secret for instance.
const DefaultKeysDir = "/etc/alvenia/keys"

// Load reads the configuration through getenv, os.Getenv in production.
func Load(
	getenv func(string) string,
) (Config, error) {
	cfg := Config{
		Listen:         defaultListen,
		WorkerInterval: time.Hour,
		BlobRoot:       DefaultBlobRoot,
		FileBlobStores: true,
		KeysDir:        DefaultKeysDir,
		KeyMaxAge:      DefaultKeyMaxAge,
	}
	if v := getenv("ALVENIA_MAX_UPLOAD"); v != "" {
		size, err := bytesize.Parse(v)
		if err != nil {
			return Config{}, fmt.Errorf("ALVENIA_MAX_UPLOAD %q: %w", v, err)
		}
		cfg.MaxUpload = size
	}
	if v := getenv("ALVENIA_KEY_MAX_AGE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("ALVENIA_KEY_MAX_AGE %q must be a positive duration such as 8760h", v)
		}
		cfg.KeyMaxAge = d
	}
	if v := getenv("ALVENIA_KEYS_DIR"); v != "" {
		if !filepath.IsAbs(v) {
			return Config{}, fmt.Errorf("ALVENIA_KEYS_DIR %q must be an absolute path", v)
		}
		cfg.KeysDir = filepath.Clean(v)
	}
	if v := getenv("ALVENIA_FILE_BLOB_STORES"); v != "" {
		allowed, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("ALVENIA_FILE_BLOB_STORES %q must be a boolean (true or false): %w", v, err)
		}
		cfg.FileBlobStores = allowed
	}
	if v := getenv("ALVENIA_BLOB_ROOT"); v != "" {
		if !filepath.IsAbs(v) {
			return Config{}, fmt.Errorf("ALVENIA_BLOB_ROOT %q must be an absolute path", v)
		}
		cfg.BlobRoot = filepath.Clean(v)
	}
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
