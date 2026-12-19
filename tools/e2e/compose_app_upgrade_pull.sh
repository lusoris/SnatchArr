#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
# Pull both previous-release images once before the planted application upgrade runs.
set -euo pipefail

label="compose-app-upgrade-pull"
# shellcheck source=tools/e2e/compose_lib.sh
. "$(dirname "$0")/compose_lib.sh"

resolve_previous_release
timeout 30 docker image inspect "$old_api_image" >/dev/null 2>&1 ||
    pull_retry timeout 120 docker pull --quiet "$old_api_image"
timeout 30 docker image inspect "$old_worker_image" >/dev/null 2>&1 ||
    pull_retry timeout 120 docker pull --quiet "$old_worker_image"
