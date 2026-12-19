-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

BEGIN;
-- Preserve a configured finite timeout; keep queued catalog locks under one second.
DO $$
BEGIN
    IF (SELECT setting::bigint FROM pg_settings WHERE name = 'lock_timeout') = 0 THEN
        PERFORM set_config('lock_timeout', '500ms', true);
    END IF;
END
$$;
-- The old FK cannot represent nonnull Whisparr references.
-- Freeze writes before the compatibility check so none can slip past it.
LOCK TABLE adult_external_refs IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM adult_external_refs
               WHERE source_kind IN ('whisparr_v2', 'whisparr_v3')
                 AND (source_instance_id IS NOT NULL OR whisparr_instance_id IS NOT NULL)) THEN
        RAISE EXCEPTION 'adult_external_refs: nonnull Whisparr references cannot be mapped back to StashBox';
    END IF;
END
$$;
CREATE OR REPLACE FUNCTION adult_external_refs_sync_provider_ids() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.source_kind IN ('whisparr_v2', 'whisparr_v3') AND NEW.source_instance_id IS NOT NULL THEN
        RAISE EXCEPTION 'adult_external_refs: ambiguous preexisting Whisparr source_instance_id references';
    END IF;
    NEW.stashbox_instance_id := CASE
        WHEN NEW.source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN NEW.source_instance_id
    END;
    NEW.whisparr_instance_id := CASE
        WHEN NEW.source_kind IN ('whisparr_v2', 'whisparr_v3') THEN NEW.source_instance_id
    END;
    RETURN NEW;
END
$$;
ALTER TABLE adult_external_refs ADD CONSTRAINT adult_external_refs_source_instance_id_fkey
    FOREIGN KEY (source_instance_id) REFERENCES adult_stashbox_instances(id)
    ON DELETE CASCADE NOT VALID;
COMMIT;
