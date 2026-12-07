// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthcheckExitsZeroOnlyWhenTheServerIsHealthy(t *testing.T) {
	for status, want := range map[int]int{http.StatusNoContent: exitOK, http.StatusServiceUnavailable: exitFailure} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(status)
		}))
		_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// Bound to every interface, as in the image: the probe goes through the loopback.
		env := map[string]string{"ALVENIA_LISTEN": ":" + port, "ALVENIA_DATABASE_URL": "postgres://unused"}
		var stderr bytes.Buffer
		code := run(context.Background(), []string{"healthcheck"}, func(k string) string { return env[k] }, strings.NewReader(""), &bytes.Buffer{}, &stderr)
		srv.Close()
		if code != want {
			t.Errorf("healthz %d: code = %d, want %d (%s)", status, code, want, stderr.String())
		}
	}
}

func TestHealthcheckFailsWhenNothingListens(t *testing.T) {
	env := map[string]string{"ALVENIA_LISTEN": "127.0.0.1:1", "ALVENIA_DATABASE_URL": "postgres://unused"}
	code := run(context.Background(), []string{"healthcheck"}, func(k string) string { return env[k] }, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if code != exitFailure {
		t.Errorf("code = %d, want %d", code, exitFailure)
	}
}
