<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->
<!-- markdownlint-disable MD013 -->

# ADR-0051: Stage migrations on tables serving requests

- **Status:** Accepted
- **Date:** 2026-12-16
- **Deciders:** lusoris
- **Related:** migration `000064` through `000072` in `api/internal/store/migrations/postgres/`; PR 1361

## Context

Adding stored generated provider columns to `adult_external_refs` rewrites the table. The original migration held `ACCESS EXCLUSIVE` while it rewrote rows, added foreign keys, and built indexes. A lock timeout bounds acquisition time, but does not bound the time a granted lock blocks request reads and writes.

The repository uses golang-migrate's pgx/v5 driver through golusoris. The installed driver executes each migration file as one SQL call without adding a transaction; files with `BEGIN` and `COMMIT` create their own transaction. A file containing `CREATE INDEX CONCURRENTLY` or `DROP INDEX CONCURRENTLY` must contain exactly that one SQL statement in both directions. A top-level `CALL` that commits batches also needs its own file.

## Decision

A migration must not hold `ACCESS EXCLUSIVE` on a table serving requests beyond brief catalog changes. Use separate numbered migrations for:

1. Nullable plain columns without a rewriting default.
2. A trigger that derives the columns for every insert or update.
3. A bounded backfill procedure that updates at most 1,000 rows per transaction and commits each batch. The migration fails if its scalar batch limit is exhausted; rerunning the procedure is safe because it selects only mismatched rows.
4. Indexes built and dropped concurrently, with one index statement per migration file. The provider foreign key references the nonpartial unique index on `instances(kind, id)` directly, so the index remains independent of the constraint stage.
5. Foreign keys and checks added `NOT VALID`, followed by validation in a later migration.
6. A short cutover that drops the old foreign key only after the new constraints are valid.

The cutover preserves provider-specific cascade and rejection of ambiguous preexisting Whisparr references. Down migrations restore the old foreign key and reject rows that cannot be represented by the old schema.

## Verification

The store integration test migrates a populated `adult_external_refs` table while a concurrent reader repeats `SELECT` with a one-second deadline. Every read must finish within that deadline. It also checks the provider columns, backfilled values, constraints, and indexes after migration. The existing per-migration up/down tests exercise the paired down files. See `api/internal/store/whisparr_online_migration_integration_test.go` and `api/internal/store/migrations_integration_test.go`.

PostgreSQL 18 documents that `NOT VALID` skips the initial table scan, `VALIDATE CONSTRAINT` uses `SHARE UPDATE EXCLUSIVE`, and `CREATE INDEX CONCURRENTLY` permits concurrent writes: [ALTER TABLE](https://www.postgresql.org/docs/18/sql-altertable.html), [CREATE INDEX](https://www.postgresql.org/docs/18/sql-createindex.html), [PL/pgSQL transaction management](https://www.postgresql.org/docs/18/plpgsql-transactions.html).
