-- SPDX-License-Identifier: EUPL-1.2
-- The OpenPGP keys a repository signs its indexes with (internal/signing), sealed as any secret: a DEK per row,
-- wrapped in the key of the repository's organization. A key being retired still signs until retires_at; a
-- repository has one current key, of no retires_at.

CREATE TABLE signing_keys (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	fingerprint text NOT NULL,
	dek bytea NOT NULL,
	key_sealed bytea NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	retires_at timestamptz,
	dek_rotated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX signing_keys_current ON signing_keys (repository_id) WHERE retires_at IS NULL;
CREATE INDEX signing_keys_repository ON signing_keys (repository_id);
