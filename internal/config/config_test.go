// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"net/netip"
	"slices"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8081" {
		t.Errorf("Listen = %q, want :8081", cfg.Listen)
	}
	if cfg.BlobRoot != "/data/blobs" {
		t.Errorf("BlobRoot = %q, want the volume of the image", cfg.BlobRoot)
	}
}

func TestLoadReadsTheCeilingOfUploads(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}))
	if err != nil || cfg.MaxUpload != 0 {
		t.Errorf("MaxUpload by default = %d, %v, want none", cfg.MaxUpload, err)
	}
	cfg, err = Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_MAX_UPLOAD": "2GiB"}))
	if err != nil || cfg.MaxUpload != 2<<30 {
		t.Errorf("MaxUpload = %d, %v, want 2 GiB", cfg.MaxUpload, err)
	}
	if _, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_MAX_UPLOAD": "2GB"})); err == nil {
		t.Error("a size in decimal gigabytes is accepted")
	}
}

func TestLoadReadsAnAbsoluteBlobRoot(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_BLOB_ROOT": "/srv/blobs/"}))
	if err != nil || cfg.BlobRoot != "/srv/blobs" {
		t.Errorf("BlobRoot = %q, %v, want /srv/blobs", cfg.BlobRoot, err)
	}
	if _, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_BLOB_ROOT": "blobs"})); err == nil {
		t.Error("a relative blob root is accepted")
	}
}

func TestLoadReadsThePositiveMaximumAgeOfKeys(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}))
	if err != nil || cfg.KeyMaxAge != 365*24*time.Hour {
		t.Errorf("KeyMaxAge by default = %v, %v, want a year", cfg.KeyMaxAge, err)
	}
	cfg, err = Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_KEY_MAX_AGE": "720h"}))
	if err != nil || cfg.KeyMaxAge != 720*time.Hour {
		t.Errorf("KeyMaxAge = %v, %v, want 720h", cfg.KeyMaxAge, err)
	}
	for _, v := range []string{"0s", "-1h", "a year"} {
		if _, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_KEY_MAX_AGE": v})); err == nil {
			t.Errorf("ALVENIA_KEY_MAX_AGE %q is accepted", v)
		}
	}
}

func TestLoadReadsAnAbsoluteKeysFolder(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}))
	if err != nil || cfg.KeysDir != DefaultKeysDir {
		t.Errorf("KeysDir by default = %q, %v, want %s", cfg.KeysDir, err, DefaultKeysDir)
	}
	cfg, err = Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_KEYS_DIR": "/run/keys/"}))
	if err != nil || cfg.KeysDir != "/run/keys" {
		t.Errorf("KeysDir = %q, %v, want /run/keys", cfg.KeysDir, err)
	}
	if _, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_KEYS_DIR": "keys"})); err == nil {
		t.Error("a relative keys folder is accepted")
	}
}

func TestFileBlobStoresAreAllowedUnlessTheInstanceSaysNo(t *testing.T) {
	for value, want := range map[string]bool{"": true, "true": true, "false": false, "0": false} {
		cfg, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_FILE_BLOB_STORES": value}))
		if err != nil || cfg.FileBlobStores != want {
			t.Errorf("ALVENIA_FILE_BLOB_STORES=%q: %v, %v; want %v", value, cfg.FileBlobStores, err, want)
		}
	}
	if _, err := Load(env(map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia", "ALVENIA_FILE_BLOB_STORES": "maybe"})); err == nil {
		t.Error("a value neither true nor false is accepted")
	}
}

func TestLoadReadsTheEnvironment(t *testing.T) {
	cfg, err := Load(env(map[string]string{"ALVENIA_LISTEN": "127.0.0.1:9000", "ALVENIA_DATABASE_URL": "postgres://db/alvenia"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9000" {
		t.Errorf("Listen = %q, want 127.0.0.1:9000", cfg.Listen)
	}
	if cfg.DatabaseURL != "postgres://db/alvenia" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
}

func TestLoadRejectsAnAddressWithoutPort(t *testing.T) {
	if _, err := Load(env(map[string]string{"ALVENIA_LISTEN": "localhost", "ALVENIA_DATABASE_URL": "postgres://db/alvenia"})); err == nil {
		t.Error("Load accepted an address without port")
	}
}

func TestLoadRequiresADatabase(t *testing.T) {
	if _, err := Load(env(nil)); err == nil {
		t.Error("Load accepted a configuration without ALVENIA_DATABASE_URL")
	}
}

func TestLoadReadsTheNetworksTheProxyMayReach(t *testing.T) {
	base := map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}
	if cfg, err := Load(env(base)); err != nil || len(cfg.ProxyAllowNetworks) != 0 {
		t.Errorf("default = %v, %v, want no internal network", cfg.ProxyAllowNetworks, err)
	}
	base["ALVENIA_PROXY_ALLOW_NETWORKS"] = "10.0.0.0/8, 192.168.1.7/24,fd00::/8"
	cfg, err := Load(env(base))
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("fd00::/8")}
	if !slices.Equal(cfg.ProxyAllowNetworks, want) {
		t.Errorf("networks = %v, want %v", cfg.ProxyAllowNetworks, want)
	}
	for _, bad := range []string{"10.0.0.1", "intranet", "10.0.0.0/8,"} {
		base["ALVENIA_PROXY_ALLOW_NETWORKS"] = bad
		if _, err := Load(env(base)); err == nil {
			t.Errorf("networks %q accepted", bad)
		}
	}
}

func TestLoadReadsTheWorkerInterval(t *testing.T) {
	base := map[string]string{"ALVENIA_DATABASE_URL": "postgres://db/alvenia"}
	cfg, err := Load(env(base))
	if err != nil || cfg.WorkerInterval != time.Hour {
		t.Errorf("default interval = %v, %v, want 1h", cfg.WorkerInterval, err)
	}
	base["ALVENIA_WORKER_INTERVAL"] = "15m"
	if cfg, err := Load(env(base)); err != nil || cfg.WorkerInterval != 15*time.Minute {
		t.Errorf("interval = %v, %v, want 15m", cfg.WorkerInterval, err)
	}
	for _, bad := range []string{"soon", "0s", "-1h"} {
		base["ALVENIA_WORKER_INTERVAL"] = bad
		if _, err := Load(env(base)); err == nil {
			t.Errorf("interval %q accepted", bad)
		}
	}
}
