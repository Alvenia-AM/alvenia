// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The types of RemoteCredentials.
const (
	RemoteBasic  = "basic"
	RemoteBearer = "bearer"
)

// RemoteCredentials authenticate a proxy to its remote: a username and a password, or a token.
type RemoteCredentials struct {
	Type     string
	Username string
	Password string
	Token    string
}

// sealedForm is the value sealed for c, as its protocol writes it: user-id:password for Basic (RFC 7617), which
// takes no colon in the user-id, and the token alone for Bearer.
func (c RemoteCredentials) sealedForm() ([]byte, error) {
	if c.Type != RemoteBasic {
		return []byte(c.Token), nil
	}
	if strings.Contains(c.Username, ":") {
		return nil, errors.New("a Basic username holds no colon")
	}
	return []byte(c.Username + ":" + c.Password), nil
}

// openForm fills c from the value sealedForm wrote.
func (c *RemoteCredentials) openForm(
	plain []byte,
) {
	if c.Type == RemoteBasic {
		c.Username, c.Password, _ = strings.Cut(string(plain), ":")
		return
	}
	c.Token = string(plain)
}

// RemoteCredentials opens the credentials repo sends its remote, or returns ErrNotFound when it sends none.
func (db *DB) RemoteCredentials(
	ctx context.Context,
	repo Repository,
) (RemoteCredentials, error) {
	var c RemoteCredentials
	var dek, sealed, wrapped []byte
	var kekID int32
	err := db.pool.QueryRow(ctx, `SELECT c.type, c.dek, c.credentials_sealed, o.kek_id, o.key_wrapped
		FROM remote_credentials c JOIN repositories r ON r.id = c.repository_id JOIN organizations o ON o.id = r.organization_id
		WHERE c.repository_id = $1`, repo.ID).Scan(&c.Type, &dek, &sealed, &kekID, &wrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("credentials of %s: %w", repo.Name, ErrNotFound)
	}
	if err != nil {
		return c, fmt.Errorf("read the credentials of %s: %w", repo.Name, err)
	}
	orgKey, err := openOrgKey(db.keys, repo.OrganizationID, kekID, wrapped)
	if err != nil {
		return c, err
	}
	row, err := openRowKey(remoteTable, repo.ID, orgKey, dek)
	if err != nil {
		return c, err
	}
	plain, err := row.open(remoteColumn, sealed)
	if err != nil {
		return c, fmt.Errorf("open the credentials of %s: %w", repo.Name, err)
	}
	c.openForm(plain)
	return c, nil
}

// SetRemoteCredentials replaces the credentials repo sends its remote; nil removes them.
func (db *DB) SetRemoteCredentials(
	ctx context.Context,
	repo Repository,
	c *RemoteCredentials,
) error {
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if c == nil {
			_, err := tx.Exec(ctx, `DELETE FROM remote_credentials WHERE repository_id = $1`, repo.ID)
			return err
		}
		orgKey, err := lockedOrgKey(ctx, tx, db.keys, repo.OrganizationID)
		if err != nil {
			return err
		}
		plain, err := c.sealedForm()
		if err != nil {
			return err
		}
		row := newRowKey(remoteTable, repo.ID)
		dek, err := row.wrapIn(orgKey)
		if err != nil {
			return err
		}
		sealed, err := row.seal(remoteColumn, plain)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO remote_credentials (repository_id, type, dek, credentials_sealed) VALUES ($1, $2, $3, $4)
			ON CONFLICT (repository_id) DO UPDATE SET type = $2, dek = $3, credentials_sealed = $4, dek_rotated_at = now()`,
			repo.ID, c.Type, dek, sealed)
		return err
	})
	if err != nil {
		return fmt.Errorf("set the credentials of %s: %w", repo.Name, err)
	}
	return nil
}

// Outage is a span during which a proxy stopped asking its remote, after failures in a row.
type Outage struct {
	ID           int64
	RepositoryID int64
	StartedAt    time.Time
	// EndedAt is nil while the outage lasts.
	EndedAt  *time.Time
	Failures int
	// LastError is the last failure of the remote, as the proxy saw it.
	LastError string
	// RetryAt is when the remote is tried again, by one request of one instance.
	RetryAt time.Time
}

const outageColumns = `id, repository_id, started_at, ended_at, failures, last_error, retry_at`

func collectOutage(
	row pgx.CollectableRow,
) (Outage, error) {
	var o Outage
	err := row.Scan(&o.ID, &o.RepositoryID, &o.StartedAt, &o.EndedAt, &o.Failures, &o.LastError, &o.RetryAt)
	return o, err
}

// OpenOutage returns the outage of repo's remote that lasts, or ErrNotFound when it is not blocked.
func (db *DB) OpenOutage(
	ctx context.Context,
	repoID int64,
) (Outage, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+outageColumns+` FROM remote_outages WHERE repository_id = $1 AND ended_at IS NULL`, repoID)
	if err != nil {
		return Outage{}, fmt.Errorf("read the outage of repository %d: %w", repoID, err)
	}
	o, err := pgx.CollectExactlyOneRow(rows, collectOutage)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, fmt.Errorf("outage of repository %d: %w", repoID, ErrNotFound)
	}
	return o, err
}

// Outages returns the outages of repo's remote, the latest first, at most limit of them.
func (db *DB) Outages(
	ctx context.Context,
	repoID int64,
	limit int,
) ([]Outage, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+outageColumns+` FROM remote_outages WHERE repository_id = $1
		ORDER BY started_at DESC, id DESC LIMIT $2`, repoID, limit)
	if err != nil {
		return nil, fmt.Errorf("read the outages of repository %d: %w", repoID, err)
	}
	return pgx.CollectRows(rows, collectOutage)
}

// StartOutage blocks repo's remote after failures in a row until retryIn has passed; an instance that blocked
// it first keeps its outage.
func (db *DB) StartOutage(
	ctx context.Context,
	repoID int64,
	failures int,
	lastError string,
	retryIn time.Duration,
) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO remote_outages (repository_id, failures, last_error, retry_at)
		VALUES ($1, $2, $3, now() + $4 * interval '1 millisecond')
		ON CONFLICT (repository_id) WHERE ended_at IS NULL DO NOTHING`, repoID, failures, lastError, retryIn.Milliseconds())
	if err != nil {
		return fmt.Errorf("block the remote of repository %d: %w", repoID, err)
	}
	return nil
}

// ClaimRetry reports whether the caller is the one to try the blocked remote again, its time come: the retry
// after it is then due in retryIn, so that the other requests and instances keep away meanwhile.
func (db *DB) ClaimRetry(
	ctx context.Context,
	outageID int64,
	retryIn time.Duration,
) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE remote_outages SET retry_at = now() + $2 * interval '1 millisecond'
		WHERE id = $1 AND ended_at IS NULL AND retry_at <= now()`, outageID, retryIn.Milliseconds())
	if err != nil {
		return false, fmt.Errorf("claim the retry of outage %d: %w", outageID, err)
	}
	return tag.RowsAffected() == 1, nil
}

// FailRetry records that the retry of an outage failed too, with its error.
func (db *DB) FailRetry(
	ctx context.Context,
	outageID int64,
	lastError string,
) error {
	if _, err := db.pool.Exec(ctx, `UPDATE remote_outages SET failures = failures + 1, last_error = $2 WHERE id = $1`, outageID, lastError); err != nil {
		return fmt.Errorf("record the retry of outage %d: %w", outageID, err)
	}
	return nil
}

// EndOutage unblocks repo's remote, which answered again.
func (db *DB) EndOutage(
	ctx context.Context,
	repoID int64,
) error {
	if _, err := db.pool.Exec(ctx, `UPDATE remote_outages SET ended_at = now() WHERE repository_id = $1 AND ended_at IS NULL`, repoID); err != nil {
		return fmt.Errorf("unblock the remote of repository %d: %w", repoID, err)
	}
	return nil
}
