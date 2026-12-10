-- SPDX-License-Identifier: EUPL-1.2
-- A hosted repository may bound the size of an upload; empty, its format's default applies.
ALTER TABLE repositories
		ADD COLUMN max_upload_bytes bigint CONSTRAINT repositories_max_upload_bytes_positive CHECK (max_upload_bytes > 0),
		ADD CONSTRAINT repositories_upload_limit_hosted CHECK (max_upload_bytes IS NULL OR type = 'hosted');
