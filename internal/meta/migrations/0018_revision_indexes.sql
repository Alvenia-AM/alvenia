-- SPDX-License-Identifier: EUPL-1.2
-- Indexes behind the foreign keys of revisions and xorbs, so that deleting a revision or a xorb scans neither table.

CREATE INDEX revisions_parent ON revisions (parent_id);
CREATE INDEX revision_refs_revision ON revision_refs (revision_id);
CREATE INDEX xet_chunks_xorb ON xet_chunks (blob_store_id, xorb_hash);
