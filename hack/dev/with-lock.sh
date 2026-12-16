#!/usr/bin/env bash

# Copyright 2026 The Railgrid Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Runs a command while holding a lock, so two runs of it never overlap:
#
#   with-lock.sh <lock-file> <command> [args...]
#
# The dev loop builds a repository add-on from two Tilt resources, its
# `<name>-init` and its server (Makefile, build-repo-addon), both in the
# add-on's directory. Run together, one build's `npm ci` deletes node_modules
# under the other's vue-tsc. The lock makes the second wait for the first.
#
# The lock is a file created atomically with bash's noclobber (`set -C`,
# O_CREAT|O_EXCL — portable to Linux and macOS, unlike flock(1), and immune to
# non-atomic coreutils mkdir implementations) holding the holder's pid. A lock
# whose holder is gone is taken over under a takeover guard so two waiters
# cannot delete a third process's fresh lock. The command's exit status is
# this script's.

set -euo pipefail

if [ $# -lt 2 ]; then
  echo "usage: $0 <lock-file> <command> [args...]" >&2
  exit 2
fi
lock=$1
shift

mkdir -p "$(dirname "$lock")"

release_lock() {
  local owner
  owner=$(cat "$lock" 2>/dev/null || true)
  if [ "$owner" = "$$" ]; then
    rm -f "$lock"
  fi
}

take_over_stale_lock() {
  local takeover="${lock}.takeover"
  if ! (set -C; printf '%s\n' "$$" >"$takeover") 2>/dev/null; then
    local taker
    taker=$(cat "$takeover" 2>/dev/null || true)
    if [ -z "$taker" ]; then
      takeover_empty_polls=$((takeover_empty_polls + 1))
    else
      takeover_empty_polls=0
    fi
    if { [ -n "$taker" ] && ! kill -0 "$taker" 2>/dev/null; } || [ "$takeover_empty_polls" -ge 3 ]; then
      rm -f "$takeover"
      takeover_empty_polls=0
    fi
    return 1
  fi
  takeover_empty_polls=0
  local holder
  holder=$(cat "$lock" 2>/dev/null || true)
  if { [ -n "$holder" ] && ! kill -0 "$holder" 2>/dev/null; } || [ "$empty_polls" -ge 3 ]; then
    echo "with-lock: taking over $lock from exited process ${holder:-unknown}" >&2
    rm -f "$lock"
    rm -f "$takeover"
    return 0
  fi
  rm -f "$takeover"
  return 1
}

trap 'release_lock' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

announced=false
empty_polls=0
takeover_empty_polls=0
until (set -C; printf '%s\n' "$$" >"$lock") 2>/dev/null; do
  holder=$(cat "$lock" 2>/dev/null || true)
  if [ -z "$holder" ]; then
    empty_polls=$((empty_polls + 1))
  else
    empty_polls=0
  fi
  if { [ -n "$holder" ] && ! kill -0 "$holder" 2>/dev/null; } || [ "$empty_polls" -ge 3 ]; then
    if take_over_stale_lock; then
      empty_polls=0
      continue
    fi
  fi
  if ! $announced; then
    echo "with-lock: waiting for $lock (held by ${holder:-a process starting up})" >&2
    announced=true
  fi
  sleep 1
done

status=0
"$@" || status=$?
exit "$status"
