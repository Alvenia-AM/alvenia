-- SPDX-License-Identifier: EUPL-1.2
-- The client certificate a proxy presents to its remote over TLS: its chain in clear, public as it is, with the
-- subject, expiry and SHA-256 fingerprint of its leaf, and its private key sealed under a DEK of its row,
-- wrapped in the key of the repository's organization.

CREATE TABLE remote_certificates (
	repository_id bigint PRIMARY KEY REFERENCES repositories (id) ON DELETE CASCADE,
	certificate text NOT NULL,
	subject text NOT NULL,
	not_after timestamptz NOT NULL,
	fingerprint text NOT NULL,
	dek bytea NOT NULL,
	key_sealed bytea NOT NULL,
	dek_rotated_at timestamptz NOT NULL DEFAULT now()
);
