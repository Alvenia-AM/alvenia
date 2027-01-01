-- SPDX-License-Identifier: EUPL-1.2
-- Revisions of the projects a repository holds as Git versions them, such as a Hugging Face model: a revision
-- lists its files by the SHA-256 of their content, and branches and tags point at revisions. refreshed_at is when
-- a proxy last read a ref from its remote.
-- Xet storage, by blob store as blobs are: a xorb is the blob of its serialized chunks, known by its Xet hash,
-- with the hash, place and size of each chunk; a Xet file is a list of chunk ranges of xorbs, known by its Xet
-- hash and by the SHA-256 of its content, which a revision file or an asset names instead of a blob's.

-- Every digest and hash is text, the existing ones too: a text compared to a char(64) cannot use the latter's index.
ALTER TABLE blobs ALTER COLUMN digest TYPE text;
ALTER TABLE assets ALTER COLUMN blob_digest TYPE text;
ALTER TABLE upload_chunks ALTER COLUMN digest TYPE text;
ALTER TABLE tokens ALTER COLUMN token_hash TYPE text;

CREATE TABLE revisions (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	project text NOT NULL,
	hash text NOT NULL,
	parent_id bigint REFERENCES revisions (id) ON DELETE SET NULL,
	message text NOT NULL DEFAULT '',
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (repository_id, project, hash)
);

-- Paths sort by their bytes, as clients page through a listing.
CREATE TABLE revision_files (
	revision_id bigint NOT NULL REFERENCES revisions (id) ON DELETE CASCADE,
	path text COLLATE "C" NOT NULL,
	digest text NOT NULL,
	size bigint NOT NULL CHECK (size >= 0),
	PRIMARY KEY (revision_id, path)
);

CREATE INDEX revision_files_digest ON revision_files (digest);

-- Content a repository received for a commit to name: a commit names what its client uploaded there, or what it
-- may read elsewhere, never content of the blob store it only knows the SHA-256 of.
CREATE TABLE revision_uploads (
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	digest text NOT NULL,
	received_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (repository_id, digest)
);

CREATE TABLE revision_refs (
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	project text NOT NULL,
	kind text NOT NULL CHECK (kind IN ('branch', 'tag')),
	name text NOT NULL,
	revision_id bigint NOT NULL REFERENCES revisions (id) ON DELETE CASCADE,
	refreshed_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (repository_id, project, kind, name)
);

CREATE TABLE xet_xorbs (
	blob_store_id bigint NOT NULL REFERENCES blob_stores (id),
	hash text NOT NULL,
	blob_digest text NOT NULL,
	chunks bytea NOT NULL,
	written_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (blob_store_id, hash)
);

CREATE INDEX xet_xorbs_blob ON xet_xorbs (blob_store_id, blob_digest);

-- The chunks a client may deduplicate against, as the specification elects them, and a xorb holding each.
CREATE TABLE xet_chunks (
	blob_store_id bigint NOT NULL,
	hash text NOT NULL,
	xorb_hash text NOT NULL,
	PRIMARY KEY (blob_store_id, hash, xorb_hash),
	FOREIGN KEY (blob_store_id, xorb_hash) REFERENCES xet_xorbs (blob_store_id, hash) ON DELETE CASCADE
);

CREATE TABLE xet_files (
	blob_store_id bigint NOT NULL REFERENCES blob_stores (id),
	hash text NOT NULL,
	digest text NOT NULL,
	size bigint NOT NULL CHECK (size >= 0),
	terms bytea NOT NULL,
	written_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (blob_store_id, hash)
);

CREATE INDEX xet_files_digest ON xet_files (blob_store_id, digest);

-- The xorbs each Xet file reads, so that the purge keeps a xorb while a file needs it.
CREATE TABLE xet_file_xorbs (
	blob_store_id bigint NOT NULL,
	file_hash text NOT NULL,
	xorb_hash text NOT NULL,
	PRIMARY KEY (blob_store_id, file_hash, xorb_hash),
	FOREIGN KEY (blob_store_id, file_hash) REFERENCES xet_files (blob_store_id, hash) ON DELETE CASCADE,
	FOREIGN KEY (blob_store_id, xorb_hash) REFERENCES xet_xorbs (blob_store_id, hash)
);

CREATE INDEX xet_file_xorbs_xorb ON xet_file_xorbs (blob_store_id, xorb_hash);
