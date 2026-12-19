#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
# Pull the pinned Playwright image once before the planted visual runs.
set -euo pipefail

# shellcheck source=tools/e2e/web_visual_image.sh
. "$(dirname "$0")/web_visual_image.sh"
# shellcheck source=tools/e2e/pull_retry.sh
. "$(dirname "$0")/pull_retry.sh"

timeout 30 docker image inspect "$PLAYWRIGHT_IMAGE" >/dev/null 2>&1 ||
    pull_retry timeout 600 docker pull --quiet "$PLAYWRIGHT_IMAGE"
