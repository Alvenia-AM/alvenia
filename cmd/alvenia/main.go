// SPDX-License-Identifier: EUPL-1.2

// Command alvenia is the single binary of the artifact repository manager.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/alvenia-am/alvenia/internal/config"
)

// Exit codes follow sysexits and stay under 128, so a shell never reads them as a signal.
const (
	exitOK             = 0
	exitUsage          = 64
	exitFailure        = 70
	exitConfig         = 78
	exitUnknownCommand = 127
)

// Commands that read the configuration.
const (
	cmdServe       = "serve"
	cmdMigrate     = "migrate"
	cmdCreateAdmin = "create-admin"
	cmdWorker      = "worker"
	cmdHealthcheck = "healthcheck"
	cmdRotateKeys  = "rotate-keys"
	cmdKeyStatus   = "key-status"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: alvenia <command>

commands:
  create-admin [--password-file <path>] [--if-none] <username>
                           create an administrator, its password read from the file or stdin; with
                           --if-none, only while no platform administrator exists
  healthcheck              exit 0 when the local server or worker answers /healthz
  key-status               report the keys in use, the key files that no longer serve, and the keys due
  migrate --pre|--post     apply the pre-migrations, before a rollout, or the post-migrations, after it
  rotate-keys              renew every key now, under the newest master and index keys of ALVENIA_KEYS_DIR
  serve                    run the HTTP server
  version                  print the version
  worker                   run the cleanup passes every ALVENIA_WORKER_INTERVAL
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(
		ctx,
		os.Args[1:],
		os.Getenv,
		os.Stdin,
		os.Stdout,
		os.Stderr,
	)
	stop()
	os.Exit(code)
}

func run(
	ctx context.Context,
	args []string,
	getenv func(string) string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
) int {
	if len(args) == 0 {
		writeUsage(stderr, "")
		return exitUsage
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	switch args[0] {
	case "version":
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			logger.Error("write the version", "error", err)
			return exitFailure
		}
		return exitOK
	case cmdServe, cmdMigrate, cmdCreateAdmin, cmdWorker, cmdHealthcheck, cmdRotateKeys, cmdKeyStatus:
		options := args[1:]
		var admin adminRequest
		if args[0] == cmdCreateAdmin {
			var err error
			if admin, err = parseAdminRequest(options); err != nil {
				writeUsage(stderr, err.Error()+"\n\n")
				return exitUsage
			}
		}
		var phase migration
		if args[0] == cmdMigrate {
			if len(options) == 1 {
				phase = migrationPhases[options[0]]
			}
			if phase == nil {
				writeUsage(stderr, "migrate takes --pre or --post\n\n")
				return exitUsage
			}
		}
		cfg, err := config.Load(getenv)
		if err != nil {
			logger.Error("invalid configuration", "error", err)
			return exitConfig
		}
		commands := map[string]func(context.Context, config.Config, *slog.Logger) error{
			cmdServe: serve,
			cmdMigrate: func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
				return migrateDatabase(ctx, cfg, logger, phase)
			},
			cmdWorker:      work,
			cmdHealthcheck: healthcheck,
			cmdRotateKeys:  rotateKeys,
			cmdKeyStatus:   keyStatus,
			cmdCreateAdmin: func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
				return createAdmin(ctx, cfg, logger, admin, stdin)
			},
		}
		if err := commands[args[0]](ctx, cfg, logger); err != nil {
			logger.Error(args[0]+" failed", "error", err)
			return exitFailure
		}
		return exitOK
	default:
		writeUsage(stderr, fmt.Sprintf("unknown command %q\n\n", args[0]))
		return exitUnknownCommand
	}
}

// writeUsage reports a usage error on stderr; a failed write there has nowhere left to be reported.
func writeUsage(
	stderr io.Writer,
	prefix string,
) {
	_, _ = io.WriteString(stderr, prefix+usage)
}
