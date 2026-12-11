// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SigningKey is an OpenPGP key a repository signs its indexes with.
type SigningKey struct {
	ID           int64
	RepositoryID int64
	Fingerprint  string
	// Private is the armored private key, opened.
	Private   string
	CreatedAt time.Time
	// RetiresAt is nil for the current key; a key being retired still signs until then.
	RetiresAt *time.Time
}

// SigningKeys returns the keys repo signs with, the current one first, then those being retired.
func (db *DB) SigningKeys(
	ctx context.Context,
	repo Repository,
) ([]SigningKey, error) {
	rows, err := db.pool.Query(ctx, `SELECT k.id, k.repository_id, k.fingerprint, k.dek, k.key_sealed, k.created_at, k.retires_at,
			o.kek_id, o.key_wrapped
		FROM signing_keys k JOIN repositories r ON r.id = k.repository_id JOIN organizations o ON o.id = r.organization_id
		WHERE k.repository_id = $1 AND (k.retires_at IS NULL OR k.retires_at > now())
		ORDER BY k.retires_at DESC NULLS FIRST, k.id DESC`, repo.ID)
	if err != nil {
		return nil, fmt.Errorf("read the signing keys of %s: %w", repo.Name, err)
	}
	// Every row joins the same organization: its key is opened once.
	var orgKey []byte
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SigningKey, error) {
		var k SigningKey
		var dek, sealed, wrapped []byte
		var kekID int32
		if err := row.Scan(&k.ID, &k.RepositoryID, &k.Fingerprint, &dek, &sealed, &k.CreatedAt, &k.RetiresAt, &kekID, &wrapped); err != nil {
			return k, err
		}
		if orgKey == nil {
			var err error
			if orgKey, err = openOrgKey(db.keys, repo.OrganizationID, kekID, wrapped); err != nil {
				return k, err
			}
		}
		key, err := openRowKey(signingTable, k.ID, orgKey, dek)
		if err != nil {
			return k, err
		}
		private, err := key.open(signingColumn, sealed)
		k.Private = string(private)
		return k, err
	})
	if err != nil {
		return nil, fmt.Errorf("open the signing keys of %s: %w", repo.Name, err)
	}
	return keys, nil
}

// SigningFingerprints returns, by repository, the keys each of repositoryIDs signs with, without opening them:
// their fingerprint and when they retire, the current key first.
func (db *DB) SigningFingerprints(
	ctx context.Context,
	repositoryIDs []int64,
) (map[int64][]SigningKey, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, repository_id, fingerprint, created_at, retires_at FROM signing_keys
		WHERE repository_id = ANY($1) AND (retires_at IS NULL OR retires_at > now())
		ORDER BY repository_id, retires_at DESC NULLS FIRST, id DESC`, repositoryIDs)
	if err != nil {
		return nil, fmt.Errorf("read the signing keys of %d repositories: %w", len(repositoryIDs), err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SigningKey, error) {
		var k SigningKey
		err := row.Scan(&k.ID, &k.RepositoryID, &k.Fingerprint, &k.CreatedAt, &k.RetiresAt)
		return k, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan the signing keys of %d repositories: %w", len(repositoryIDs), err)
	}
	byRepository := map[int64][]SigningKey{}
	for _, k := range keys {
		byRepository[k.RepositoryID] = append(byRepository[k.RepositoryID], k)
	}
	return byRepository, nil
}

// retireSigningKeys makes way in tx for a new key of repo: without a transition every older key goes; with one,
// those retired already go for good and the current key retires after transition.
func retireSigningKeys(
	ctx context.Context,
	tx pgx.Tx,
	repo Repository,
	transition time.Duration,
) error {
	if transition == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM signing_keys WHERE repository_id = $1`, repo.ID); err != nil {
			return fmt.Errorf("drop the signing keys of %s: %w", repo.Name, err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM signing_keys WHERE repository_id = $1 AND retires_at <= now()`, repo.ID); err != nil {
		return fmt.Errorf("drop the retired signing keys of %s: %w", repo.Name, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE signing_keys SET retires_at = now() + $2::interval
		WHERE repository_id = $1 AND retires_at IS NULL`, repo.ID, transition); err != nil {
		return fmt.Errorf("retire the signing key of %s: %w", repo.Name, err)
	}
	return nil
}

// SetSigningKey makes private repo's current key. The key it replaces signs on for transition, a periodic
// rotation letting clients import the new key; with none, as after a leak, every older key is dropped at once.
func (db *DB) SetSigningKey(
	ctx context.Context,
	repo Repository,
	fingerprint string,
	private string,
	transition time.Duration,
) (SigningKey, error) {
	if transition < 0 {
		return SigningKey{}, fmt.Errorf("set the signing key of %s: a negative transition of %v", repo.Name, transition)
	}
	k := SigningKey{RepositoryID: repo.ID, Fingerprint: fingerprint, Private: private}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		orgKey, err := lockedOrgKey(ctx, tx, db.keys, repo.OrganizationID)
		if err != nil {
			return err
		}
		if err := retireSigningKeys(ctx, tx, repo, transition); err != nil {
			return err
		}
		if k.ID, err = nextID(ctx, tx, signingTable); err != nil {
			return err
		}
		row := newRowKey(signingTable, k.ID)
		dek, err := row.wrapIn(orgKey)
		if err != nil {
			return err
		}
		sealed, err := row.seal(signingColumn, []byte(private))
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO signing_keys (id, repository_id, fingerprint, dek, key_sealed)
			OVERRIDING SYSTEM VALUE VALUES ($1, $2, $3, $4, $5) RETURNING created_at`, k.ID, repo.ID, fingerprint, dek, sealed).
			Scan(&k.CreatedAt)
	})
	if err != nil {
		return SigningKey{}, fmt.Errorf("set the signing key of %s: %w", repo.Name, err)
	}
	return k, nil
}
