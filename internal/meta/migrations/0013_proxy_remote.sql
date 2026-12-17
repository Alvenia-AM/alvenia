-- SPDX-License-Identifier: EUPL-1.2
-- What a proxy keeps of its remote: how long it remembers a path the remote lacks, the credentials it sends it,
-- sealed as any secret (a DEK per row, wrapped in the key of the repository's organization), and the outages
-- during which it stopped asking it, kept for audit; a proxy has at most one outage open, of no ended_at.

ALTER TABLE repositories ADD COLUMN not_found_cache_seconds integer NOT NULL DEFAULT 3600
	CHECK (not_found_cache_seconds >= 0);

CREATE TABLE remote_credentials (
	repository_id bigint PRIMARY KEY REFERENCES repositories (id) ON DELETE CASCADE,
	type text NOT NULL CHECK (type IN ('basic', 'bearer')),
	dek bytea NOT NULL,
	credentials_sealed bytea NOT NULL,
	dek_rotated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE remote_outages (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	started_at timestamptz NOT NULL DEFAULT now(),
	ended_at timestamptz,
	failures integer NOT NULL CHECK (failures > 0),
	last_error text NOT NULL,
	retry_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX remote_outages_open ON remote_outages (repository_id) WHERE ended_at IS NULL;
CREATE INDEX remote_outages_repository ON remote_outages (repository_id, started_at DESC);
