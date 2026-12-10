-- SPDX-License-Identifier: EUPL-1.2
-- Values at rest are sealed (internal/seal): an organization's key is wrapped by a master key (KEK), and each
-- row's data key (DEK) by its organization's key, or by a KEK for users. The Go step seals the existing rows.
-- The *_rotated_at dates tell the worker which keys have outlived ALVENIA_KEY_MAX_AGE.

ALTER TABLE organizations ADD COLUMN kek_id integer, ADD COLUMN key_wrapped bytea, ADD COLUMN dek bytea,
		ADD COLUMN name_sealed bytea, ADD COLUMN key_rotated_at timestamptz NOT NULL DEFAULT now(),
		ADD COLUMN dek_rotated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE users ADD COLUMN kek_id integer, ADD COLUMN dek bytea, ADD COLUMN username_sealed bytea,
		ADD COLUMN username_index bytea, ADD COLUMN index_id integer,
		ADD COLUMN dek_rotated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE blob_stores ADD COLUMN dek bytea, ADD COLUMN config_sealed bytea,
		ADD COLUMN dek_rotated_at timestamptz NOT NULL DEFAULT now();

-- alvenia:go-step

ALTER TABLE organizations DROP COLUMN name, ALTER COLUMN kek_id SET NOT NULL, ALTER COLUMN key_wrapped SET NOT NULL,
		ALTER COLUMN dek SET NOT NULL, ALTER COLUMN name_sealed SET NOT NULL;
ALTER TABLE users DROP COLUMN username, ALTER COLUMN kek_id SET NOT NULL, ALTER COLUMN dek SET NOT NULL,
		ALTER COLUMN username_sealed SET NOT NULL, ALTER COLUMN username_index SET NOT NULL,
		ALTER COLUMN index_id SET NOT NULL, ADD CONSTRAINT users_username_index_key UNIQUE (username_index);
ALTER TABLE blob_stores DROP COLUMN config, ALTER COLUMN dek SET NOT NULL, ALTER COLUMN config_sealed SET NOT NULL;
