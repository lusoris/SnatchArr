-- SPDX-License-Identifier: EUPL-1.2
-- SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>

-- One CALL is required: the runner does not wrap migrations in a transaction.
CALL adult_external_refs_backfill_provider_ids();
