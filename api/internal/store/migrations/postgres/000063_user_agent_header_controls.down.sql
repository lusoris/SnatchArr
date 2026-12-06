-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
-- SPDX-License-Identifier: EUPL-1.2

-- Down drops the check. The reset value cannot be restored: the old one was never sendable as a
-- header, so down keeps the current value.
ALTER TABLE settings DROP CONSTRAINT settings_user_agent_header_check;
