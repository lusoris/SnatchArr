-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

ALTER TABLE adult_external_refs VALIDATE CONSTRAINT adult_external_refs_instance_scope_check;
ALTER TABLE adult_external_refs VALIDATE CONSTRAINT adult_external_refs_stashbox_instance_id_fkey;
ALTER TABLE adult_external_refs VALIDATE CONSTRAINT adult_external_refs_whisparr_instance_fkey;
