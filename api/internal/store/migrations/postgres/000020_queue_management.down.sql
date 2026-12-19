-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
-- SPDX-License-Identifier: EUPL-1.2

DROP TABLE IF EXISTS queue_strikes;
DROP TABLE IF EXISTS queue_policies;
-- Migration 000064's down step adds this trigger function; the table drop above takes the
-- trigger but not the function, so a full rollback removes it here.
DROP FUNCTION IF EXISTS queue_policies_keep_blocklist_false();
