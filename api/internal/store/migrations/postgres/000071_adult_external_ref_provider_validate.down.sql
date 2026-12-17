-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

-- The cutover down adds the old FK NOT VALID; validate it without a table rewrite.
ALTER TABLE adult_external_refs VALIDATE CONSTRAINT adult_external_refs_source_instance_id_fkey;
