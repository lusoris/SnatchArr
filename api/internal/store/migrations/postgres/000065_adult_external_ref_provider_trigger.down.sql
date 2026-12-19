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
DROP PROCEDURE adult_external_refs_backfill_provider_ids();
DROP TRIGGER adult_external_refs_sync_provider_ids ON adult_external_refs;
DROP FUNCTION adult_external_refs_sync_provider_ids();
COMMIT;
