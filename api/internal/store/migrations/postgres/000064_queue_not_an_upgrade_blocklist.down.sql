-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
--
-- SPDX-License-Identifier: EUPL-1.2

-- After the up migration every stored not_an_upgrade blocklist false is an operator choice.
-- Stepping down keeps each value and records such a false in column
-- not_an_upgrade_blocklist_kept, so a later up migration preserves it. Version 63 names its
-- columns when it saves a policy and never writes this one, so a save while stepped down keeps
-- the record; the rules document itself is left unchanged. A policy whose blocklist is true at
-- step-down has no record, so a trigger records a later save that turns it from true to false:
-- that is an operator choice. A false saved over an absent or false value is the old default
-- and is not recorded. The up migration drops the trigger. A full rollback drops the column
-- and the trigger with queue_policies.
ALTER TABLE queue_policies ADD COLUMN IF NOT EXISTS not_an_upgrade_blocklist_kept BOOLEAN;

UPDATE queue_policies
SET not_an_upgrade_blocklist_kept = TRUE
WHERE (rules->'not_an_upgrade'->'blocklist') = 'false'::jsonb;

CREATE OR REPLACE FUNCTION queue_policies_keep_blocklist_false() RETURNS trigger AS $$
BEGIN
    IF (NEW.rules->'not_an_upgrade'->'blocklist') = 'false'::jsonb
       AND (OLD.rules->'not_an_upgrade'->'blocklist') = 'true'::jsonb THEN
        NEW.not_an_upgrade_blocklist_kept = TRUE;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS queue_policies_keep_blocklist_false ON queue_policies;
CREATE TRIGGER queue_policies_keep_blocklist_false
    BEFORE UPDATE ON queue_policies
    FOR EACH ROW EXECUTE FUNCTION queue_policies_keep_blocklist_false();
