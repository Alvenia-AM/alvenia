-- SPDX-License-Identifier: EUPL-1.2
ALTER TABLE repositories ADD COLUMN anonymous_read boolean NOT NULL DEFAULT false;

CREATE TABLE users (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	username text NOT NULL UNIQUE,
	password_hash text NOT NULL,
	admin boolean NOT NULL DEFAULT false,
	created_at timestamptz NOT NULL DEFAULT now()
);

-- Only the SHA-256 of a token is kept: the token itself is shown once, at creation.
CREATE TABLE tokens (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	user_id bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	name text NOT NULL,
	token_hash char(64) NOT NULL UNIQUE,
	created_at timestamptz NOT NULL DEFAULT now(),
	expires_at timestamptz,
	UNIQUE (user_id, name)
);

-- write implies read.
CREATE TABLE repository_permissions (
	user_id bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	permission text NOT NULL CHECK (permission IN ('read', 'write')),
	PRIMARY KEY (user_id, repository_id)
);
