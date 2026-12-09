-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
-- SPDX-License-Identifier: EUPL-1.2

-- A user_agent saved before the header control check may hold an ASCII control other than tab,
-- or DEL. net/http refuses such a value as a header, and every settings save now rejects it, so
-- reset it to the empty built-in default, the same route migration 000062 took. PostgreSQL text
-- cannot hold NUL, so the class starts at 0x01.
UPDATE settings SET user_agent = '' WHERE user_agent ~ '[\x01-\x08\x0a-\x1f\x7f]';

-- The check keeps such a value out after the reset too: a writer that skips the settings service
-- validation, such as a replica still on the old check during a rolling upgrade, fails its save
-- instead of storing a header net/http refuses.
ALTER TABLE settings ADD CONSTRAINT settings_user_agent_header_check
    CHECK (user_agent !~ '[\x01-\x08\x0a-\x1f\x7f]');
