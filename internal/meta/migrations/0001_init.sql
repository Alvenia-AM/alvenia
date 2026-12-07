-- SPDX-License-Identifier: EUPL-1.2
CREATE TABLE blob_stores (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name text NOT NULL UNIQUE,
	type text NOT NULL CHECK (type IN ('file', 's3')),
	config jsonb NOT NULL
);

-- Every blob a store holds, so orphans can be found without listing the store itself.
CREATE TABLE blobs (
	blob_store_id bigint NOT NULL REFERENCES blob_stores (id),
	digest char(64) NOT NULL,
	size bigint NOT NULL CHECK (size >= 0),
	created_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (blob_store_id, digest)
);

CREATE TABLE repositories (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name text NOT NULL UNIQUE,
	format text NOT NULL,
	type text NOT NULL CHECK (type IN ('hosted', 'proxy', 'group')),
	-- A group stores nothing: it only resolves through its members.
	blob_store_id bigint REFERENCES blob_stores (id),
	remote_url text,
	metadata_max_age_seconds integer NOT NULL DEFAULT 86400 CHECK (metadata_max_age_seconds >= 0),
	created_at timestamptz NOT NULL DEFAULT now(),
	CHECK ((type = 'group') = (blob_store_id IS NULL)),
	CHECK ((type = 'proxy') = (remote_url IS NOT NULL))
);

CREATE TABLE group_members (
	group_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	member_id bigint NOT NULL REFERENCES repositories (id),
	position integer NOT NULL,
	PRIMARY KEY (group_id, member_id),
	UNIQUE (group_id, position),
	CHECK (group_id <> member_id)
);

CREATE TABLE components (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	namespace text NOT NULL DEFAULT '',
	name text NOT NULL,
	version text NOT NULL DEFAULT '',
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (repository_id, namespace, name, version)
);

CREATE TABLE assets (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	component_id bigint REFERENCES components (id) ON DELETE CASCADE,
	path text NOT NULL,
	blob_digest char(64) NOT NULL,
	size bigint NOT NULL CHECK (size >= 0),
	content_type text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	-- When a proxy last confirmed the asset against its remote.
	verified_at timestamptz NOT NULL DEFAULT now(),
	last_downloaded_at timestamptz,
	UNIQUE (repository_id, path)
);

CREATE INDEX assets_blob_digest ON assets (blob_digest);
CREATE INDEX assets_component_id ON assets (component_id);
