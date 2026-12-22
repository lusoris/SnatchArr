-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

CREATE UNIQUE INDEX CONCURRENTLY instances_kind_id_key ON instances (kind, id);
