#!/usr/bin/env bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Visual baseline of the public pages (gap audit C15-03). Runs the Playwright project
# "visual" inside the Playwright image pinned in web/e2e/visual-image.env, so the pixels never
# depend on the host's fonts, browsers or GPU. The baseline lives in web/e2e/visual.
#
#   make web-visual                   compare the pages with the baseline
#   make web-visual-update            rewrite the baseline; review the image diff before committing
#
# SNATCHARR_VISUAL_PLANT=<case> plants a visual change (web/e2e/visual.test.ts); the run must
# fail. make web-visual pulls the image once, then runs every planted case through
# tools/e2e/planted.sh and one clean run.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=tools/e2e/web_visual_image.sh
. "$(dirname "$0")/web_visual_image.sh"

update=
mode=ro
case "${1:-}" in
"") ;;
--update)
    update=--update-snapshots
    mode=rw
    ;;
*)
    echo "usage: tools/e2e/web_visual.sh [--update]" >&2
    exit 2
    ;;
esac

results=$root/web/test-results
mkdir -p "$root/web/e2e/visual" "$results"
# shellcheck source=tools/e2e/pull_retry.sh
. "$(dirname "$0")/pull_retry.sh"
timeout 30 docker image inspect "$PLAYWRIGHT_IMAGE" >/dev/null 2>&1 || {
    echo "web-visual: image is not pulled; run make web-visual" >&2
    exit 1
}
# The web tree is copied inside the container without node_modules and build output, so the
# host's install is never touched; only the baseline (read-only unless --update) and
# web/test-results (Playwright replaces its visual directory) are mounted writable.
docker run --pull never --rm --ipc=host --user "$(id -u):$(id -g)" \
    -e HOME=/tmp -e CI=1 \
    -e SNATCHARR_VISUAL=1 -e SNATCHARR_VISUAL_DIR=/baseline -e SNATCHARR_VISUAL_OUT=/results/visual \
    -e SNATCHARR_VISUAL_PLANT="${SNATCHARR_VISUAL_PLANT:-}" -e UPDATE="$update" \
    -v "$root/web:/src:ro" -v "$root/web/e2e/visual:/baseline:$mode" -v "$results:/results" \
    "$PLAYWRIGHT_IMAGE" bash -euo pipefail -c '
        mkdir /tmp/web
        tar -C /src --exclude=./node_modules --exclude=./build --exclude=./.svelte-kit \
            --exclude=./test-results --exclude=./playwright-report -cf - . | tar -C /tmp/web -xf -
        cd /tmp/web
        # Node 25 and later ship no corepack, so pnpm is installed through npm at the version
        # web/package.json names in packageManager (a "+sha..." suffix is dropped for npm).
        pm=$(node -p "require(\"./package.json\").packageManager")
        npm install --global --prefix /tmp/pm --no-audit --no-fund --loglevel=error "${pm%%+*}"
        export PATH=/tmp/pm/bin:$PATH
        pnpm install --frozen-lockfile --reporter=silent
        pnpm exec playwright test --project visual $UPDATE'
