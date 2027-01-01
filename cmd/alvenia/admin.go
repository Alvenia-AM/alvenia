// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// adminRequest is what create-admin is asked: the administrator's name, the file holding their password, empty
// for stdin, and whether to create them only while no platform administrator exists.
type adminRequest struct {
	username     string
	passwordFile string
	ifNone       bool
}

// parseAdminRequest reads the arguments of create-admin, its options before the name.
func parseAdminRequest(
	args []string,
) (adminRequest, error) {
	var req adminRequest
	fs := flag.NewFlagSet(cmdCreateAdmin, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&req.passwordFile, "password-file", "", "")
	fs.BoolVar(&req.ifNone, "if-none", false, "")
	if err := fs.Parse(args); err != nil {
		return adminRequest{}, err
	}
	if fs.NArg() != 1 {
		return adminRequest{}, errors.New("create-admin takes its options, then the username: create-admin [--password-file <path>] [--if-none] <username>")
	}
	req.username = fs.Arg(0)
	return req, nil
}

// createAdmin bootstraps a platform administrator, who also administers the default organization so the first
// repositories can be made. The password comes from a file, as a container mounts a secret, or from stdin, so it
// stays out of the process list.
func createAdmin(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
	req adminRequest,
	stdin io.Reader,
) error {
	password, err := readPassword(req.passwordFile, stdin)
	if err != nil {
		return err
	}
	pool, keys, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	org, err := meta.New(pool, keys).OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		return fmt.Errorf("find the default organization: %w", err)
	}
	id, created, err := auth.New(pool, keys).CreateAdministrator(ctx, req.username, password, org.ID, req.ifNone)
	if err != nil {
		return err
	}
	if !created {
		logger.Info("a platform administrator exists, none created")
		return nil
	}
	logger.Info("administrator created", "user_id", id, "username", req.username)
	return nil
}

// readPassword reads the first line of the file at path, or of stdin when path is empty.
func readPassword(
	path string,
	stdin io.Reader,
) (string, error) {
	source := stdin
	if path != "" {
		f, err := os.Open(filepath.Clean(path))
		if err != nil {
			return "", fmt.Errorf("read the password: %w", err)
		}
		defer func() {
			_ = f.Close()
		}()
		source = f
	}
	line, err := bufio.NewReader(source).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", errors.New("no password given")
	}
	return password, nil
}
