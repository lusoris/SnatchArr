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
ALTER TABLE adult_external_refs
    DROP CONSTRAINT adult_external_refs_whisparr_instance_fkey,
    DROP CONSTRAINT adult_external_refs_stashbox_instance_id_fkey,
    DROP CONSTRAINT adult_external_refs_instance_scope_check;
COMMIT;
