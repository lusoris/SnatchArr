-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
--
-- SPDX-License-Identifier: EUPL-1.2

-- After the up migration every stored not_an_upgrade blocklist false is an operator choice.
-- Stepping down keeps each value and records such a false in column
-- not_an_upgrade_blocklist_kept, so a later up migration preserves it. Version 63 names its
-- columns when it saves a policy and never writes this one, so a save while stepped down keeps
-- the record; the rules document itself is left unchanged. A full rollback drops the column
-- with queue_policies.
ALTER TABLE queue_policies ADD COLUMN IF NOT EXISTS not_an_upgrade_blocklist_kept BOOLEAN;

UPDATE queue_policies
SET not_an_upgrade_blocklist_kept = TRUE
WHERE (rules->'not_an_upgrade'->'blocklist') = 'false'::jsonb;
