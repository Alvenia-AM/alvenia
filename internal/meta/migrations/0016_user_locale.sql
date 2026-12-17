-- SPDX-License-Identifier: EUPL-1.2
-- The language a user chose for the web interface, such as "fr"; without one, their browser's is used.

ALTER TABLE users ADD COLUMN locale text;
