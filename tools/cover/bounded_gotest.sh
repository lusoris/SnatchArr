#!/bin/sh
# SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
# SPDX-License-Identifier: EUPL-1.2
#
# Run `go test` with an explicit positive timeout of at most 30m (1800s). Under .ONESHELL a
# multi-line Makefile recipe shares one shell, so an audit cannot inspect a bare `go test` line
# inside it; this wrapper enforces the bound and refuses any second timeout flag on the command
# line or in the effective GOFLAGS (`go env GOFLAGS`).
#
#   tools/cover/bounded_gotest.sh TIMEOUT [-C DIR] [GO TEST ARG...]
#
# Exit status: go's (`go env` or `go test`), or 2 on a usage or bound error.
set -eu

MAX_TIMEOUT_SECONDS=1800
MAX_GOFLAGS_BYTES=65536

# die_usage MESSAGE: write MESSAGE to stderr and exit 2.
die_usage() {
  printf 'bounded_gotest.sh: %s\n' "$1" >&2
  exit 2
}

# check_timeout VALUE: require 1..6 ASCII digits + s|m, decimal > 0 and <= 30m (1800s).
check_timeout() {
  raw=$1
  case "$raw" in
    *s)
      unit=s
      digits=${raw%s}
      ;;
    *m)
      unit=m
      digits=${raw%m}
      ;;
    *)
      die_usage "invalid timeout '$raw': want positive <digits>s or <digits>m, at most 30m (${MAX_TIMEOUT_SECONDS}s)"
      ;;
  esac
  case "$digits" in
    '' | *[!0-9]*)
      die_usage "invalid timeout '$raw': want positive <digits>s or <digits>m, at most 30m (${MAX_TIMEOUT_SECONDS}s)"
      ;;
  esac
  if [ "${#digits}" -gt 6 ]; then
    die_usage "invalid timeout '$raw': more than 6 digits (max 30m / ${MAX_TIMEOUT_SECONDS}s)"
  fi
  while [ "${digits#0}" != "$digits" ]; do
    digits=${digits#0}
  done
  if [ -z "$digits" ]; then
    die_usage "invalid timeout '$raw': must be positive, at most 30m (${MAX_TIMEOUT_SECONDS}s)"
  fi
  if [ "$unit" = m ]; then
    seconds=$((digits * 60))
  else
    seconds=$digits
  fi
  if [ "$seconds" -gt "$MAX_TIMEOUT_SECONDS" ]; then
    die_usage "timeout '$raw' (${seconds}s) exceeds maximum bound 30m (${MAX_TIMEOUT_SECONDS}s)"
  fi
}

# is_timeout_flag ARG: succeed when ARG sets go test's or the test binary's timeout flag.
is_timeout_flag() {
  case "$1" in
    -timeout | -timeout=* | --timeout | --timeout=* | \
    -test.timeout | -test.timeout=* | --test.timeout | --test.timeout=*)
      return 0
      ;;
  esac
  return 1
}

# is_binary_timeout_flag ARG: succeed when ARG sets the test binary's -test.timeout flag.
is_binary_timeout_flag() {
  case "$1" in
    -test.timeout | -test.timeout=* | --test.timeout | --test.timeout=*)
      return 0
      ;;
  esac
  return 1
}

# takes_separate_value ARG: succeed when go test consumes the next word as ARG's value.
takes_separate_value() {
  arg_flag=$1
  case "$arg_flag" in
    --*) arg_flag=-${arg_flag#--} ;;
  esac
  case "$arg_flag" in
    -test.*) arg_short=-${arg_flag#-test.} ;;
    *) arg_short=$arg_flag ;;
  esac
  case "$arg_flag" in
    -p | -asmflags | -compiler | -buildmode | -gcflags | -gccgoflags | \
    -mod | -modfile | -overlay | -installsuffix | -ldflags | -pgo | -pkgdir | \
    -tags | -toolexec | -debug-actiongraph | -debug-runtime-trace | -debug-trace | \
    -covermode | -coverpkg | -o | -exec | -vet)
      return 0
      ;;
  esac
  case "$arg_short" in
    -bench | -benchtime | -blockprofile | -blockprofilerate | -count | \
    -coverprofile | -cpu | -cpuprofile | -fuzz | -fuzzminimizetime | -fuzztime | \
    -list | -memprofile | -memprofilerate | -mutexprofile | -mutexprofilefraction | \
    -outputdir | -parallel | -run | -shuffle | -skip | -trace)
      return 0
      ;;
  esac
  return 1
}

# check_args ARG...: refuse repeated timeout flags before -args/--args, and -test.timeout after.
check_args() {
  after_args=0
  prev_takes_val=0
  for arg in "$@"; do
    if [ "$after_args" -eq 0 ]; then
      if is_timeout_flag "$arg"; then
        die_usage "repeated timeout flag '$arg' is not allowed"
      fi
      if [ "$prev_takes_val" -eq 1 ]; then
        prev_takes_val=0
        continue
      fi
      case "$arg" in
        -C | --C | -C=* | --C=*)
          die_usage "$arg must appear immediately after TIMEOUT with a directory argument"
          ;;
        -args | --args)
          after_args=1
          ;;
        *)
          if takes_separate_value "$arg"; then
            prev_takes_val=1
          fi
          ;;
      esac
    elif is_binary_timeout_flag "$arg"; then
      die_usage "repeated test binary timeout flag '$arg' after -args is not allowed"
    fi
  done
}

# check_goflags TEXT: split go env GOFLAGS like cmd/internal/quoted.Split and refuse timeouts.
check_goflags() {
  s=$1
  if [ "${#s}" -gt "$MAX_GOFLAGS_BYTES" ]; then
    die_usage "GOFLAGS exceeds ${MAX_GOFLAGS_BYTES} bytes"
  fi
  dq='"'
  sq="'"
  while [ -n "$s" ]; do
    case "$s" in
      [[:space:]]*)
        s=${s#?}
        continue
        ;;
      "$dq"*)
        s=${s#"$dq"}
        case "$s" in
          *"$dq"*) tok=${s%%"$dq"*}; s=${s#*"$dq"} ;;
          *) die_usage "unterminated double quote in GOFLAGS" ;;
        esac
        ;;
      "$sq"*)
        s=${s#"$sq"}
        case "$s" in
          *"$sq"*) tok=${s%%"$sq"*}; s=${s#*"$sq"} ;;
          *) die_usage "unterminated single quote in GOFLAGS" ;;
        esac
        ;;
      *)
        case "$s" in
          *[[:space:]]*) tok=${s%%[[:space:]]*}; s=${s#*[[:space:]]} ;;
          *) tok=$s; s= ;;
        esac
        ;;
    esac
    if is_timeout_flag "$tok"; then
      die_usage "timeout flag '$tok' in GOFLAGS is not allowed"
    fi
  done
}

if [ "$#" -lt 1 ]; then
  die_usage "usage: bounded_gotest.sh TIMEOUT [-C DIR] [GO TEST ARG...] (max 30m / ${MAX_TIMEOUT_SECONDS}s)"
fi
timeout_arg=$1
shift
check_timeout "$timeout_arg"

has_chdir=0
chdir=
if [ "$#" -ge 1 ]; then
  case "$1" in
    -C | --C)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then
        die_usage "$1 requires a directory argument"
      fi
      has_chdir=1
      chdir=$2
      shift 2
      ;;
    -C= | --C=)
      die_usage "$1 requires a directory argument"
      ;;
    -C=*)
      has_chdir=1
      chdir=${1#-C=}
      shift
      ;;
    --C=*)
      has_chdir=1
      chdir=${1#--C=}
      shift
      ;;
  esac
fi

check_args "$@"

env_rc=0
if [ "$has_chdir" -eq 1 ]; then
  goflags=$(go -C "$chdir" env GOFLAGS) || env_rc=$?
else
  goflags=$(go env GOFLAGS) || env_rc=$?
fi
if [ "$env_rc" -ne 0 ]; then
  exit "$env_rc"
fi
check_goflags "$goflags"

if [ "$has_chdir" -eq 1 ]; then
  exec go -C "$chdir" test "-timeout=$timeout_arg" "$@"
fi
exec go test "-timeout=$timeout_arg" "$@"
