#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Pull one image with pull_retry and a 120 s bound per try for CI jobs that name this script in their pull budget.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
    printf '%s\n' 'usage: pull_image.sh IMAGE' >&2
    exit 2
fi

here=$(dirname "$0")
# shellcheck source=tools/e2e/pull_retry.sh
. "$here/../e2e/pull_retry.sh"
pull_retry timeout 120 docker pull --quiet "$1"
