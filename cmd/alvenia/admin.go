// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/config"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// createAdmin bootstraps a platform administrator, who also administers the default organization so the first
// repositories can be made; the password comes from stdin so it stays out of the process list.
func createAdmin(
	ctx context.Context,
	cfg config.Config,
	logger *slog.Logger,
	username string,
	stdin io.Reader,
) error {
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read the password: %w", err)
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return errors.New("no password on stdin")
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer pool.Close()
	db := meta.New(pool)
	org, err := db.OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		return fmt.Errorf("find the default organization: %w", err)
	}
	id, err := auth.New(pool).CreateUser(ctx, username, password, true)
	if err != nil {
		return err
	}
	if err := db.SetMembership(ctx, id, org.ID, meta.OrgAdmin); err != nil {
		return fmt.Errorf("user %d is created but not yet administrator of the default organization (add the membership): %w", id, err)
	}
	logger.Info("administrator created", "user_id", id, "username", username)
	return nil
}
