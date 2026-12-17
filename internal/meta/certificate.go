// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CertificateInfo describes a proxy's client certificate by its leaf, without its private key.
type CertificateInfo struct {
	Subject  string
	NotAfter time.Time
	// Fingerprint is the SHA-256 of the leaf, in lowercase hex.
	Fingerprint string
}

// ClientCertificate is the certificate a proxy presents to its remote over TLS: its PEM chain, the leaf first,
// and the PEM private key of the leaf.
type ClientCertificate struct {
	CertificateInfo
	Chain      string
	PrivateKey string
}

// The table of the private keys of proxies' client certificates, and their sealed column.
const (
	certificatesTable    = "remote_certificates"
	certificateKeyColumn = "key"
)

// certificateColumns reads the CertificateInfo of the repository r, each column null when it has none.
const certificateColumns = `(SELECT subject FROM remote_certificates WHERE repository_id = r.id),
	(SELECT not_after FROM remote_certificates WHERE repository_id = r.id),
	(SELECT fingerprint FROM remote_certificates WHERE repository_id = r.id)`

type certificateRow struct {
	subject     *string
	notAfter    *time.Time
	fingerprint *string
}

func (c certificateRow) info() *CertificateInfo {
	if c.subject == nil || c.notAfter == nil || c.fingerprint == nil {
		return nil
	}
	return &CertificateInfo{Subject: *c.subject, NotAfter: *c.notAfter, Fingerprint: *c.fingerprint}
}

// ClientCertificate opens the certificate repo presents to its remote, or returns ErrNotFound when it has none.
func (db *DB) ClientCertificate(
	ctx context.Context,
	repo Repository,
) (ClientCertificate, error) {
	var c ClientCertificate
	var dek, sealed, wrapped []byte
	var kekID int32
	err := db.pool.QueryRow(ctx, `SELECT c.certificate, c.subject, c.not_after, c.fingerprint, c.dek, c.key_sealed, o.kek_id, o.key_wrapped
		FROM remote_certificates c JOIN repositories r ON r.id = c.repository_id JOIN organizations o ON o.id = r.organization_id
		WHERE c.repository_id = $1`, repo.ID).Scan(&c.Chain, &c.Subject, &c.NotAfter, &c.Fingerprint, &dek, &sealed, &kekID, &wrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("client certificate of %s: %w", repo.Name, ErrNotFound)
	}
	if err != nil {
		return c, fmt.Errorf("read the client certificate of %s: %w", repo.Name, err)
	}
	orgKey, err := openOrgKey(db.keys, repo.OrganizationID, kekID, wrapped)
	if err != nil {
		return c, err
	}
	row, err := openRowKey(certificatesTable, repo.ID, orgKey, dek)
	if err != nil {
		return c, err
	}
	key, err := row.open(certificateKeyColumn, sealed)
	if err != nil {
		return c, fmt.Errorf("open the client certificate of %s: %w", repo.Name, err)
	}
	c.PrivateKey = string(key)
	return c, nil
}

// SetClientCertificate replaces the certificate repo presents to its remote; nil removes it.
func (db *DB) SetClientCertificate(
	ctx context.Context,
	repo Repository,
	c *ClientCertificate,
) error {
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if c == nil {
			_, err := tx.Exec(ctx, `DELETE FROM remote_certificates WHERE repository_id = $1`, repo.ID)
			return err
		}
		orgKey, err := lockedOrgKey(ctx, tx, db.keys, repo.OrganizationID)
		if err != nil {
			return err
		}
		row := newRowKey(certificatesTable, repo.ID)
		dek, err := row.wrapIn(orgKey)
		if err != nil {
			return err
		}
		sealed, err := row.seal(certificateKeyColumn, []byte(c.PrivateKey))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO remote_certificates (repository_id, certificate, subject, not_after, fingerprint, dek, key_sealed)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (repository_id) DO UPDATE SET certificate = $2, subject = $3, not_after = $4, fingerprint = $5, dek = $6,
				key_sealed = $7, dek_rotated_at = now()`,
			repo.ID, c.Chain, c.Subject, c.NotAfter, c.Fingerprint, dek, sealed)
		return err
	})
	if err != nil {
		return fmt.Errorf("set the client certificate of %s: %w", repo.Name, err)
	}
	return nil
}
