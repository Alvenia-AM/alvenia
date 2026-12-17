// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"slices"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxCertificateSize bounds the PEM chain and key of a client certificate, far above a chain of a few certificates.
const maxCertificateSize = 64 << 10

// CertificateChange sets the client certificate a proxy presents to its remote, from its PEM chain, the leaf
// first, and the PEM private key of the leaf, or removes it.
type CertificateChange struct {
	Chain      string
	PrivateKey string
	Remove     bool
}

// clientCertificate reads change, nil for a removal: a chain and an unencrypted key that pair, a leaf still
// valid and fit to authenticate a client.
func clientCertificate(
	change *CertificateChange,
	now time.Time,
) (*meta.ClientCertificate, error) {
	if change.Remove {
		if change.Chain != "" || change.PrivateKey != "" {
			return nil, Invalid("a client certificate is either set or removed")
		}
		return nil, nil
	}
	if len(change.Chain)+len(change.PrivateKey) > maxCertificateSize {
		return nil, Invalid("a client certificate and its key take at most %d KiB", maxCertificateSize>>10)
	}
	pair, err := tls.X509KeyPair([]byte(change.Chain), []byte(change.PrivateKey))
	if err != nil {
		return nil, Invalid("the client certificate and its key must be PEM, the key unencrypted, and pair: %v", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, Invalid("the client certificate: %v", err)
	}
	if now.After(leaf.NotAfter) {
		return nil, Invalid("the client certificate expired on %s", leaf.NotAfter.UTC().Format(time.DateOnly))
	}
	if len(leaf.ExtKeyUsage) > 0 && !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) && !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageAny) {
		return nil, Invalid("the certificate is not for client authentication: its extended key usage leaves it out")
	}
	sum := sha256.Sum256(leaf.Raw)
	return &meta.ClientCertificate{
		CertificateInfo: meta.CertificateInfo{Subject: leaf.Subject.String(), NotAfter: leaf.NotAfter, Fingerprint: hex.EncodeToString(sum[:])},
		Chain:           change.Chain,
		PrivateKey:      change.PrivateKey,
	}, nil
}

// setClientCertificate stores cert as the one repo presents, or removes it for nil, and returns what repo then has.
func (a *Admin) setClientCertificate(
	ctx context.Context,
	repo meta.Repository,
	cert *meta.ClientCertificate,
) (*meta.CertificateInfo, error) {
	if err := a.db.SetClientCertificate(ctx, repo, cert); err != nil || cert == nil {
		return nil, err
	}
	return &cert.CertificateInfo, nil
}
