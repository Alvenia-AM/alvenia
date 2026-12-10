<!-- SPDX-License-Identifier: EUPL-1.2 -->
# Post-migrations

A schema changes in two steps, so the old and the new version run side by side during a rollout:

- **Pre-migrations** (`../NNNN_label.sql`, applied by `alvenia migrate --pre` before the rollout) only add: tables, columns, indexes, copies of data. Nothing the running version reads goes away.
- **Post-migrations** (this folder, `NNNN_label.sql`, applied by `alvenia migrate --post` once the rollout is over) remove what no version still reads: old columns, tables, indexes and constraints.

`migrate --post` refuses while a pre-migration is missing or while an instance of an older version has been seen in the last 90 seconds: every `serve` and `worker` records the schema it reads in `instances` every 30 seconds.

A post-migration shares the numbering of the pre-migrations: `0012_drop_old_name.sql` here cleans up after `../0012_new_name.sql`. It must never remove what the version just deployed still reads, and it is the point of no return: once applied, the previous version cannot run against the database any more, so a rollback happens before it.

The schema version is all `migrate --post` knows of a running instance. A post-migration may therefore only remove what an earlier schema version stopped reading: a release whose code stops reading a column without any pre-migration cannot drop that column in the same release, since its instances and those of the previous release report the same version. It drops it in a later release, or the release adds a pre-migration, even an empty one. The check also runs once, before the post-migrations: an older instance started after it, by a rollback in progress, is not seen.
