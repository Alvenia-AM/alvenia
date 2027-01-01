// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
	"github.com/alvenia-am/alvenia/internal/task"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		env    map[string]string
		code   int
		stdout string
		stderr string
	}{
		{name: "version prints the build version", args: []string{"version"}, code: exitOK, stdout: "dev\n"},
		{name: "no command prints the usage", args: nil, code: exitUsage, stderr: "usage: alvenia"},
		{name: "unknown command is named", args: []string{"nope"}, code: exitUnknownCommand, stderr: `unknown command "nope"`},
		{name: "migrate needs --pre or --post", args: []string{"migrate"}, code: exitUsage, stderr: "migrate takes --pre or --post"},
		{name: "migrate refuses another option", args: []string{"migrate", "--all"}, code: exitUsage, stderr: "migrate takes --pre or --post"},
		{name: "migrate refuses both phases at once", args: []string{"migrate", "--pre", "--post"}, code: exitUsage, stderr: "migrate takes --pre or --post"},
		{name: "migrate reports an unreachable database", args: []string{"migrate", "--pre"}, env: map[string]string{"ALVENIA_DATABASE_URL": "postgres://127.0.0.1:1/none?connect_timeout=2"}, code: exitFailure, stderr: "migrate failed"},
		{name: "serve refuses an invalid configuration", args: []string{"serve"}, env: map[string]string{"ALVENIA_LISTEN": "nope"}, code: exitConfig, stderr: "invalid configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			getenv := func(key string) string {
				return tt.env[key]
			}
			code := run(context.Background(), tt.args, getenv, strings.NewReader(""), &stdout, &stderr)
			if code != tt.code {
				t.Errorf("code = %d, want %d", code, tt.code)
			}
			if stdout.String() != tt.stdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.stdout)
			}
			if !strings.Contains(stderr.String(), tt.stderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.stderr)
			}
		})
	}
}

func TestExitCodesSurvivePosixTruncation(t *testing.T) {
	for _, code := range []int{exitOK, exitUsage, exitFailure, exitConfig, exitUnknownCommand} {
		if code != code%256 || code >= 128 {
			t.Errorf("exit code %d is not a valid POSIX status under 128", code)
		}
	}
}

func TestServeAnswersThenStopsCleanlyOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveOn(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), logger)
	}()

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("GET /healthz = %d, want 204", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveOn returned %v after cancel, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveOn did not return after cancel")
	}
}

func TestServeReportsAnAddressInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
	}()
	var stderr bytes.Buffer
	getenv := func(key string) string {
		return map[string]string{
			"ALVENIA_LISTEN":       ln.Addr().String(),
			"ALVENIA_DATABASE_URL": "postgres://db/alvenia",
		}[key]
	}
	if code := run(context.Background(), []string{"serve"}, getenv, strings.NewReader(""), io.Discard, &stderr); code != exitFailure {
		t.Errorf("code = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "address already in use") {
		t.Errorf("stderr = %q, want the bind error", stderr.String())
	}
}

// databaseEnv is the environment of a command reaching a test database, with a keys folder of its own.
func databaseEnv(
	t *testing.T,
) func(string) string {
	env := map[string]string{"ALVENIA_DATABASE_URL": metatest.URL(t), "ALVENIA_KEYS_DIR": sealtest.Dir(t)}
	return func(key string) string {
		return env[key]
	}
}

func TestServeReturnsWhenItsServerFailsWhileTheContextLives(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		cfg := config.Config{DatabaseURL: getenv("ALVENIA_DATABASE_URL"), KeysDir: getenv("ALVENIA_KEYS_DIR")}
		done <- serveListener(t.Context(), ln, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	// Wait until it answers, then pull the listener from under it: Serve fails, the context still lives.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if resp, err := http.Get("http://" + ln.Addr().String() + "/healthz"); err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("serve never answered")
		}
	}
	// The first heartbeat races the first answer: give it a moment.
	for deadline := time.Now().Add(5 * time.Second); instances(t, getenv) != 1; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("running serve never recorded its instance")
		}
	}
	_ = ln.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("serve returned nil after its server failed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve hung after its server failed, waiting for the live updates")
	}
	if n := instances(t, getenv); n != 0 {
		t.Errorf("stopped serve left %d instances, want none", n)
	}
}

func TestMigrateBringsTheDatabaseUpToDate(t *testing.T) {
	getenv := databaseEnv(t)
	for i, upToDate := range []bool{false, true} {
		var stderr bytes.Buffer
		if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, &stderr); code != exitOK {
			t.Fatalf("code = %d, stderr %s", code, stderr.String())
		}
		applied := strings.Contains(stderr.String(), `"msg":"migration applied"`)
		if applied == upToDate || strings.Contains(stderr.String(), `"applied":0`) != upToDate {
			t.Errorf("run %d: stderr = %s, want migrations applied only on the first run", i+1, stderr.String())
		}
	}
}

func TestMigratePostWaitsForThePreMigrations(t *testing.T) {
	getenv := databaseEnv(t)
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"migrate", "--post"}, getenv, strings.NewReader(""), io.Discard, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "run migrate first") {
		t.Errorf("--post on an empty database = %d, %s; want a failure asking for the pre-migrations", code, stderr.String())
	}
	for _, phase := range []string{"--pre", "--post"} {
		if code := run(context.Background(), []string{"migrate", phase}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
			t.Errorf("migrate %s = %d, want %d", phase, code, exitOK)
		}
	}
}

func TestTheImageHealthCheckProbesTheWorkerOnceAPassSucceeded(t *testing.T) {
	db := databaseEnv(t)
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	getenv := func(key string) string {
		if key == "ALVENIA_LISTEN" {
			return listen
		}
		return db(key)
	}
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"worker"}, getenv, strings.NewReader(""), io.Discard, io.Discard)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for run(context.Background(), []string{"healthcheck"}, getenv, strings.NewReader(""), io.Discard, io.Discard) != exitOK {
		if time.Now().After(deadline) {
			t.Fatal("the image's health check still fails on the worker 10 seconds after it started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("the worker stopped with %d, want %d", code, exitOK)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not stop with its context")
	}
}

func TestAWorkerWithNoPassSucceededAnswersUnavailable(t *testing.T) {
	rec := httptest.NewRecorder()
	workerHealth(task.New(nil, nil, nil)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/healthz of a worker that never ran a pass = %d, want 503", rec.Code)
	}
}

func TestRotateKeysLetsTheOldMasterKeyBeRemoved(t *testing.T) {
	getenv := databaseEnv(t)
	dir := getenv("ALVENIA_KEYS_DIR")
	command := func(args []string, stdin string) int {
		t.Helper()
		var stderr bytes.Buffer
		code := run(context.Background(), args, getenv, strings.NewReader(stdin), io.Discard, &stderr)
		if code != exitOK {
			t.Logf("%v: %s", args, stderr.String())
		}
		return code
	}
	if code := command([]string{"migrate", "--pre"}, ""); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	if code := command([]string{"create-admin", "ann"}, "s3cret\n"); code != exitOK {
		t.Fatalf("create-admin = %d", code)
	}
	for _, name := range []string{"kek-2", "index-2"} {
		next := base64.StdEncoding.EncodeToString(seal.NewKey())
		if err := os.WriteFile(filepath.Join(dir, name), []byte(next), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := command([]string{"rotate-keys"}, ""); code != exitOK {
		t.Fatalf("rotate-keys = %d", code)
	}
	for _, name := range []string{"kek-1", "index-1"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// create-admin opens the default organization's key, which only kek-2 can open now, and refuses ann, whose
	// name only index-2 can find.
	if code := command([]string{"create-admin", "root"}, "s3cret\n"); code != exitOK {
		t.Errorf("create-admin with the old keys removed = %d, want %d", code, exitOK)
	}
	if code := run(context.Background(), []string{"create-admin", "ann"}, getenv, strings.NewReader("other\n"), io.Discard, io.Discard); code != exitFailure {
		t.Errorf("ann again, with the old index key removed = %d, want %d", code, exitFailure)
	}
	if code := command([]string{"key-status"}, ""); code != exitOK {
		t.Errorf("key-status = %d", code)
	}
}

func TestOnlyAnOlderKeyFileNothingDependsOnIsUnused(t *testing.T) {
	got := unused([]int32{1, 2, 3}, 3, map[int32]int{2: 4})
	if len(got) != 1 || got[0] != 1 {
		t.Errorf("unused = %v, want [1]: 2 still wraps keys and 3 is the current key", got)
	}
}

func TestCreateAdminReadsThePasswordFromStdin(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	cases := []struct {
		name  string
		args  []string
		stdin string
		code  int
	}{
		{name: "missing username", args: []string{"create-admin"}, code: exitUsage},
		{name: "empty password", args: []string{"create-admin", "root"}, stdin: "\n", code: exitFailure},
		{name: "created", args: []string{"create-admin", "root"}, stdin: "s3cret\n", code: exitOK},
		{name: "duplicate", args: []string{"create-admin", "root"}, stdin: "other\n", code: exitFailure},
	}
	for _, c := range cases {
		var stderr bytes.Buffer
		if code := run(context.Background(), c.args, getenv, strings.NewReader(c.stdin), io.Discard, &stderr); code != c.code {
			t.Errorf("%s: code %d, want %d (%s)", c.name, code, c.code, stderr.String())
		}
	}
}

func TestCreateAdminReadsAFileAndCreatesTheFirstAdministratorOnlyWhenAsked(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	// The cases run in order on one database, each counting the administrators the ones before it made.
	for _, c := range []struct {
		name   string
		args   []string
		code   int
		admins int
	}{
		{"the first, from a file", []string{"create-admin", "--if-none", "--password-file", password, "root"}, exitOK, 1},
		{"another, only if none", []string{"create-admin", "--if-none", "--password-file", password, "other"}, exitOK, 1},
		{"another, asked", []string{"create-admin", "--password-file", password, "second"}, exitOK, 2},
		{"from a missing file", []string{"create-admin", "--password-file", filepath.Join(dir, "missing"), "third"}, exitFailure, 2},
		{"without a name", []string{"create-admin", "--if-none"}, exitUsage, 2},
		{"with an unknown option", []string{"create-admin", "--force", "fourth"}, exitUsage, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(context.Background(), c.args, getenv, strings.NewReader(""), io.Discard, &stderr); code != c.code {
				t.Errorf("code %d, want %d (%s)", code, c.code, stderr.String())
			}
			if n := countRows(t, getenv, administrators); n != c.admins {
				t.Errorf("%d administrators, want %d", n, c.admins)
			}
		})
	}
	if n := countRows(t, getenv, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("%d users, want the 2 administrators created", n)
	}
}

// administrators counts the platform administrators who administer an organization too, as create-admin makes
// them: created with that role, never without.
const administrators = `SELECT count(*) FROM users u WHERE platform_admin AND EXISTS (SELECT 1 FROM memberships m WHERE m.user_id = u.id AND m.role = 'admin')`

func TestRunsOfCreateAdminIfNoneAtOnceCreateOneAdministrator(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	var wg sync.WaitGroup
	for _, name := range []string{"one", "two", "three", "four"} {
		wg.Go(func() {
			if code := run(context.Background(), []string{"create-admin", "--if-none", name}, getenv, strings.NewReader("s3cret\n"), io.Discard, io.Discard); code != exitOK {
				t.Errorf("create-admin --if-none %s = %d", name, code)
			}
		})
	}
	wg.Wait()
	if n := countRows(t, getenv, administrators); n != 1 {
		t.Errorf("%d administrators after runs at once, want 1", n)
	}
	if n := countRows(t, getenv, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("%d users after runs at once, want the administrator alone", n)
	}
	if n := countRows(t, getenv, `SELECT count(*) FROM memberships`); n != 1 {
		t.Errorf("%d memberships after runs at once, want the administrator's alone", n)
	}
}

func TestWorkerRunsUntilItsContextEnds(t *testing.T) {
	getenv := databaseEnv(t)
	if code := run(context.Background(), []string{"migrate", "--pre"}, getenv, strings.NewReader(""), io.Discard, io.Discard); code != exitOK {
		t.Fatalf("migrate = %d", code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, []string{"worker"}, getenv, strings.NewReader(""), io.Discard, &stderr)
	}()
	time.Sleep(500 * time.Millisecond)
	if n := instances(t, getenv); n != 1 {
		t.Errorf("running worker recorded %d instances, want 1", n)
	}
	cancel()
	select {
	case code := <-done:
		if code != exitOK || !strings.Contains(stderr.String(), "cleanup pass done") {
			t.Errorf("worker = %d, %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not stop")
	}
	// Forgotten before its pool closed: a heartbeat outliving the pool could not delete its row.
	if n := instances(t, getenv); n != 0 {
		t.Errorf("stopped worker left %d instances, want none", n)
	}
}

// instances counts the running instances recorded in the database of getenv.
func instances(
	t *testing.T,
	getenv func(string) string,
) int {
	t.Helper()
	return countRows(t, getenv, "SELECT count(*) FROM instances")
}

// countRows returns the count query gives, on the database of getenv.
func countRows(
	t *testing.T,
	getenv func(string) string,
	query string,
) int {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), getenv("ALVENIA_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = conn.Close(context.Background())
	}()
	var n int
	if err := conn.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
