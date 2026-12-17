-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
--
-- SPDX-License-Identifier: EUPL-1.2

-- Migration 000064: switch stored not_an_upgrade blocklist false to true (#1581).
-- The old default was false and every policy save stores the effective value, so a stored
-- false is the old default, and with it the *arr can grab the same release again.
-- A false the down migration marked with blocklist_kept was an operator choice made
-- after an earlier upgrade and stays false; the marker is removed.
-- Rows without not_an_upgrade key or with blocklist true or absent stay byte-identical.
UPDATE queue_policies
SET rules = jsonb_set(rules, '{not_an_upgrade,blocklist}', 'true'::jsonb)
WHERE (rules->'not_an_upgrade'->'blocklist') = 'false'::jsonb
  AND NOT (rules->'not_an_upgrade' ? 'blocklist_kept');

UPDATE queue_policies
SET rules = rules #- '{not_an_upgrade,blocklist_kept}'
WHERE rules->'not_an_upgrade' ? 'blocklist_kept';
