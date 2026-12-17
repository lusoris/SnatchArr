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
-- The old FK prevents new Whisparr refs until the validated provider FKs exist.
ALTER TABLE adult_external_refs DROP CONSTRAINT adult_external_refs_source_instance_id_fkey;
CREATE OR REPLACE FUNCTION adult_external_refs_sync_provider_ids() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.stashbox_instance_id := CASE
        WHEN NEW.source_kind IN ('stashbox', 'tpdb_rest', 'stash_local', 'local_fs') THEN NEW.source_instance_id
    END;
    NEW.whisparr_instance_id := CASE
        WHEN NEW.source_kind IN ('whisparr_v2', 'whisparr_v3') THEN NEW.source_instance_id
    END;
    RETURN NEW;
END
$$;
COMMIT;
