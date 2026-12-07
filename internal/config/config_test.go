// SPDX-License-Identifier: EUPL-1.2

package config

import (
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
