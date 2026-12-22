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
-- The provider FK can use the concurrently built nonpartial unique index directly.
ALTER TABLE adult_external_refs
    ADD CONSTRAINT adult_external_refs_instance_scope_check
        CHECK (source_instance_id IS NULL OR stashbox_instance_id IS NOT NULL OR whisparr_instance_id IS NOT NULL) NOT VALID,
    ADD CONSTRAINT adult_external_refs_stashbox_instance_id_fkey
        FOREIGN KEY (stashbox_instance_id) REFERENCES adult_stashbox_instances(id)
        ON DELETE CASCADE NOT VALID,
    ADD CONSTRAINT adult_external_refs_whisparr_instance_fkey
        FOREIGN KEY (source_kind, whisparr_instance_id) REFERENCES instances(kind, id)
        ON DELETE CASCADE NOT VALID;
COMMIT;
