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
          AND (source_instance_id IS NOT NULL OR whisparr_instance_id IS NOT NULL)
    ) THEN
        RAISE EXCEPTION 'adult_external_refs: nonnull Whisparr references cannot be mapped back to StashBox';
    END IF;
END
$$;

ALTER TABLE adult_external_refs
    DROP CONSTRAINT adult_external_refs_whisparr_instance_fkey;

ALTER TABLE adult_external_refs
    DROP CONSTRAINT adult_external_refs_stashbox_instance_id_fkey,
    DROP CONSTRAINT adult_external_refs_instance_scope_check;

DROP INDEX idx_adult_external_refs_whisparr_instance;
DROP INDEX idx_adult_external_refs_stashbox_instance;

ALTER TABLE adult_external_refs
    DROP COLUMN whisparr_instance_id,
    DROP COLUMN stashbox_instance_id;

ALTER TABLE instances
    DROP CONSTRAINT instances_kind_id_key;

ALTER TABLE adult_external_refs
    ADD CONSTRAINT adult_external_refs_source_instance_id_fkey
        FOREIGN KEY (source_instance_id)
        REFERENCES adult_stashbox_instances(id)
        ON DELETE CASCADE;

COMMIT;
