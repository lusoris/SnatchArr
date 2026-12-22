-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

CREATE INDEX CONCURRENTLY idx_adult_external_refs_stashbox_instance
    ON adult_external_refs (stashbox_instance_id);
