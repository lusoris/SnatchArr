# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
# Validate the Playwright image pin used by both the pull and visual test scripts.

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=web/e2e/visual-image.env
. "$root/web/e2e/visual-image.env"

case "$PLAYWRIGHT_IMAGE" in
mcr.microsoft.com/playwright:v*-noble@sha256:*) ;;
*)
    echo "web-visual: PLAYWRIGHT_IMAGE \"$PLAYWRIGHT_IMAGE\" is not a noble image pinned by version and digest" >&2
    exit 1
    ;;
esac
image_version=${PLAYWRIGHT_IMAGE#*:v}
image_version=${image_version%%-*}
lock_version=$(sed -n "s|^  '@playwright/test@\([0-9.]*\)':.*|\1|p" "$root/web/pnpm-lock.yaml" | head -1)
if [ "$image_version" != "$lock_version" ]; then
    echo "web-visual: image Playwright $image_version differs from @playwright/test $lock_version in web/pnpm-lock.yaml" >&2
    exit 1
fi
