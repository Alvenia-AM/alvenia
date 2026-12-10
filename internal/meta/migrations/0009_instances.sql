-- SPDX-License-Identifier: EUPL-1.2
-- Each running serve and worker tells the schema it reads, every 30 seconds: migrate --post waits until no
-- instance of an older schema has been seen lately.
CREATE TABLE instances (
		id text PRIMARY KEY,
		role text NOT NULL CHECK (role IN ('serve', 'worker')),
		schema_version integer NOT NULL,
		seen_at timestamptz NOT NULL DEFAULT now()
);
