-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
--
-- SPDX-License-Identifier: EUPL-1.2

-- Migration 000064: switch stored not_an_upgrade blocklist false to true (#1581).
-- The old default was false and every policy save stores the effective value, so a stored
-- false is the old default, and with it the *arr can grab the same release again.
-- A false the down migration recorded in column not_an_upgrade_blocklist_kept was an operator
-- choice made after an earlier upgrade and stays false. The record is a column, not a marker
-- inside rules, because version 63 replaces the whole rules document on every policy save but
-- names its columns in the upsert and leaves this one alone. The down migration also adds a
-- trigger that records a true-to-false save made on version 63; it is dropped here with the
-- column, before the update, so the update cannot fire it.
-- Rows without not_an_upgrade key or with blocklist true or absent keep their rules unchanged.
ALTER TABLE queue_policies ADD COLUMN IF NOT EXISTS not_an_upgrade_blocklist_kept BOOLEAN;

DROP TRIGGER IF EXISTS queue_policies_keep_blocklist_false ON queue_policies;
DROP FUNCTION IF EXISTS queue_policies_keep_blocklist_false();

UPDATE queue_policies
SET rules = jsonb_set(rules, '{not_an_upgrade,blocklist}', 'true'::jsonb)
WHERE (rules->'not_an_upgrade'->'blocklist') = 'false'::jsonb
  AND not_an_upgrade_blocklist_kept IS NOT TRUE;

ALTER TABLE queue_policies DROP COLUMN not_an_upgrade_blocklist_kept;
