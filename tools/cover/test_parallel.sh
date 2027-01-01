#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Print the package limit: a valid GOMAXPROCS, else the CPU count of nproc, else of getconf; never above 16.

set -eu

cap=16
valid_positive() {
  # A valid count has no sign, leading zero, or non-decimal digit.
  case "$1" in
    ''|0*|*[!0-9]*) return 1 ;;
    *) return 0 ;;
  esac
}

limit() {
  # Compare long decimal values by length before using shell arithmetic.
  value="$1"
  if [ "${#value}" -gt 2 ]; then
    printf '%s\n' "$cap"
  elif [ "$value" -gt "$cap" ]; then
    printf '%s\n' "$cap"
  else
    printf '%s\n' "$value"
  fi
}

if valid_positive "${GOMAXPROCS-}"; then
  limit "$GOMAXPROCS"
  exit 0
fi

cpus=''
if command -v nproc >/dev/null 2>&1; then
  # GNU nproc reads both variables as its answer.
  cpus=$(unset OMP_NUM_THREADS OMP_THREAD_LIMIT; nproc 2>/dev/null) || cpus=''
fi
if ! valid_positive "$cpus"; then
  cpus=''
  if command -v getconf >/dev/null 2>&1; then
    cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null) || cpus=''
  fi
fi
if valid_positive "$cpus"; then
  limit "$cpus"
else
  echo 'test_parallel.sh: CPU count unavailable; using 1' >&2
  printf '%s\n' 1
fi
