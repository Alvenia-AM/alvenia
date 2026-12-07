-- SPDX-License-Identifier: EUPL-1.2
-- When the blob was last written, so the orphan purge spares a blob an upload is about to reference.
ALTER TABLE blobs RENAME COLUMN created_at TO written_at;

-- Assets neither downloaded nor written (or revalidated) for this many days are deleted; NULL keeps them.
ALTER TABLE repositories ADD COLUMN cleanup_unused_days integer CHECK (cleanup_unused_days > 0);

CREATE INDEX assets_last_used ON assets (repository_id, greatest(last_downloaded_at, verified_at));
CREATE INDEX tokens_expires_at ON tokens (expires_at) WHERE expires_at IS NOT NULL;
