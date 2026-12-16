-- SPDX-License-Identifier: EUPL-1.2
-- An upload received in chunks over several requests, which any instance continues: the session, and its chunks
-- in order, each stored as a blob of the repository's blob store. The orphan purge spares the blobs a chunk
-- references; the worker deletes the sessions idle for too long, and their chunks with them.

CREATE TABLE upload_sessions (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	token text NOT NULL DEFAULT gen_random_uuid()::text UNIQUE,
	repository_id bigint NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
	path text NOT NULL,
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX upload_sessions_updated ON upload_sessions (updated_at);

CREATE TABLE upload_chunks (
	session_id bigint NOT NULL REFERENCES upload_sessions (id) ON DELETE CASCADE,
	position int NOT NULL CHECK (position >= 0),
	blob_store_id bigint NOT NULL,
	digest char(64) NOT NULL,
	size bigint NOT NULL CHECK (size >= 0),
	PRIMARY KEY (session_id, position),
	FOREIGN KEY (blob_store_id, digest) REFERENCES blobs (blob_store_id, digest)
);
CREATE INDEX upload_chunks_blob ON upload_chunks (blob_store_id, digest);
