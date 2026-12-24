# shellcheck shell=bash
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Disable bash-4 builtins when sourced via BASH_ENV so a bash-5 test run catches their use.
# Sourced only (never executed), so it sets no shell options: strict mode here would leak into every bash run.
enable -n mapfile readarray
