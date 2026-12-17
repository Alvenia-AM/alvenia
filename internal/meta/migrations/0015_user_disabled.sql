-- SPDX-License-Identifier: EUPL-1.2
-- A user account disabled by a platform administrator, since disabled_at: it cannot sign in, nor use a web
-- session it opened before, until it is enabled again; its memberships and permissions are kept.

ALTER TABLE users ADD COLUMN disabled_at timestamptz;
