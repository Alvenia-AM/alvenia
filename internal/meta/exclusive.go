// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// exclusiveClass is the first key of the advisory locks Exclusive takes, apart from every other lock of Alvenia.
const exclusiveClass = 0x6578636c // "excl"

// Exclusive runs fn while no other call of any instance runs for the same name, such as the read, change and
// write of one package's metadata. fn runs outside any transaction, under a lock held on a connection of its
// own, out of the pool: calls waiting for their turn never take the connections the running one needs.
func (db *DB) Exclusive(
	ctx context.Context,
	name string,
	fn func() error,
) error {
	conn, err := pgx.ConnectConfig(ctx, db.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() {
		_ = conn.Close(context.WithoutCancel(ctx))
	}()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1, hashtext($2))`, exclusiveClass, name); err != nil {
		return fmt.Errorf("lock %s: %w", name, err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1, hashtext($2))`, exclusiveClass, name)
	}()
	return fn()
}
