-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

BEGIN;

-- Acquire both parents before locking their referencing table.
-- The local 5s lock_timeout applies only when none is set (0); a finite configured value is kept.
DO $$
BEGIN
  IF (SELECT setting::bigint FROM pg_settings WHERE name = 'lock_timeout') = 0 THEN
    PERFORM set_config('lock_timeout', '5s', true);
  END IF;
END
$$;
LOCK TABLE instances IN ACCESS EXCLUSIVE MODE;
LOCK TABLE adult_stashbox_instances IN SHARE ROW EXCLUSIVE MODE;
LOCK TABLE adult_external_refs IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM adult_external_refs
        WHERE source_kind IN ('whisparr_v2', 'whisparr_v3')
          AND source_instance_id IS NOT NULL
    ) THEN
        RAISE EXCEPTION 'adult_external_refs: ambiguous preexisting Whisparr source_instance_id references';
    END IF;
END
$$;

ALTER TABLE instances
    ADD CONSTRAINT instances_kind_id_key UNIQUE (kind, id);

ALTER TABLE adult_external_refs
    DROP CONSTRAINT adult_external_refs_source_instance_id_fkey;

ALTER TABLE adult_external_refs
    ADD COLUMN stashbox_instance_id UUID GENERATED ALWAYS AS (
        CASE WHEN source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN source_instance_id END
    ) STORED,
    ADD COLUMN whisparr_instance_id UUID GENERATED ALWAYS AS (
        CASE WHEN source_kind IN ('whisparr_v2', 'whisparr_v3') THEN source_instance_id END
    ) STORED;

ALTER TABLE adult_external_refs
    ADD CONSTRAINT adult_external_refs_instance_scope_check
        CHECK (source_instance_id IS NULL OR stashbox_instance_id IS NOT NULL OR whisparr_instance_id IS NOT NULL),
    ADD CONSTRAINT adult_external_refs_stashbox_instance_id_fkey
        FOREIGN KEY (stashbox_instance_id)
        REFERENCES adult_stashbox_instances(id)
        ON DELETE CASCADE;

ALTER TABLE adult_external_refs
    ADD CONSTRAINT adult_external_refs_whisparr_instance_fkey
        FOREIGN KEY (source_kind, whisparr_instance_id)
        REFERENCES instances(kind, id)
        ON DELETE CASCADE;

CREATE INDEX idx_adult_external_refs_stashbox_instance
    ON adult_external_refs (stashbox_instance_id);

CREATE INDEX idx_adult_external_refs_whisparr_instance
    ON adult_external_refs (source_kind, whisparr_instance_id);

COMMIT;
