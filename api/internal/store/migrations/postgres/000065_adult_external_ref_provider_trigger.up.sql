-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

BEGIN;
-- Bound a queued catalog lock so new requests do not wait behind it.
DO $$
BEGIN
    IF (SELECT setting::bigint FROM pg_settings WHERE name = 'lock_timeout') = 0 THEN
        PERFORM set_config('lock_timeout', '500ms', true);
    END IF;
END
$$;
CREATE FUNCTION adult_external_refs_sync_provider_ids() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    -- Keep old-FK semantics until the validated provider FKs replace it.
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
CREATE TRIGGER adult_external_refs_sync_provider_ids
    BEFORE INSERT OR UPDATE ON adult_external_refs
    FOR EACH ROW EXECUTE FUNCTION adult_external_refs_sync_provider_ids();
CREATE PROCEDURE adult_external_refs_backfill_provider_ids()
LANGUAGE plpgsql AS $$
DECLARE
    updated_rows INTEGER;
BEGIN
    IF EXISTS (SELECT 1 FROM adult_external_refs
               WHERE source_kind IN ('whisparr_v2', 'whisparr_v3')
                 AND source_instance_id IS NOT NULL) THEN
        RAISE EXCEPTION 'adult_external_refs: ambiguous preexisting Whisparr source_instance_id references';
    END IF;
    FOR batch_number IN 1..10000 LOOP
        WITH batch AS (
            SELECT id FROM adult_external_refs
            WHERE stashbox_instance_id IS DISTINCT FROM CASE
                WHEN source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN source_instance_id END
               OR whisparr_instance_id IS DISTINCT FROM CASE
                WHEN source_kind IN ('whisparr_v2', 'whisparr_v3') THEN source_instance_id END
            ORDER BY id LIMIT 1000 FOR UPDATE
        )
        UPDATE adult_external_refs AS r
        SET stashbox_instance_id = CASE
                WHEN r.source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN r.source_instance_id END,
            whisparr_instance_id = CASE
                WHEN r.source_kind IN ('whisparr_v2', 'whisparr_v3') THEN r.source_instance_id END
        FROM batch WHERE r.id = batch.id;
        GET DIAGNOSTICS updated_rows = ROW_COUNT;
        COMMIT;
        IF updated_rows = 0 THEN
            RETURN;
        END IF;
    END LOOP;
    IF EXISTS (SELECT 1 FROM adult_external_refs
               WHERE stashbox_instance_id IS DISTINCT FROM CASE
                   WHEN source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN source_instance_id END
                  OR whisparr_instance_id IS DISTINCT FROM CASE
                   WHEN source_kind IN ('whisparr_v2', 'whisparr_v3') THEN source_instance_id END) THEN
        RAISE EXCEPTION 'adult_external_refs: backfill exceeded 10000 batches';
    END IF;
END
$$;
COMMIT;
