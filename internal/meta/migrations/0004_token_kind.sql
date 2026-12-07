-- SPDX-License-Identifier: EUPL-1.2
-- A web session is a token too; its kind, rather than its name, tells it from a token a user issued.
-- The default lets an older binary, which names no kind, still insert tokens during a rolling upgrade.
ALTER TABLE tokens ADD COLUMN kind text NOT NULL DEFAULT 'token' CHECK (kind IN ('token', 'session'));
-- Sessions were the expiring tokens named session- and 12 hex digits by the sign-in.
UPDATE tokens SET kind = 'session' WHERE name ~ '^session-[0-9a-f]{12}$' AND expires_at IS NOT NULL;
