#!/usr/bin/env bash
set -euo pipefail

root=$(CDPATH= cd "$(dirname "$0")" && pwd -P)

# Start clean even inside an Orpheus agent. Children find the binary directly
# so recursive invocations keep their newly assigned agent context.
exec env -i \
  HOME="$root/home" \
  XDG_CONFIG_HOME="$root/config" \
  XDG_DATA_HOME="$root/data" \
  XDG_STATE_HOME="$root/state" \
  GIT_CONFIG_NOSYSTEM=1 GIT_CEILING_DIRECTORIES="$root" \
  PATH="$root/bin:$PATH" \
  TERM="${TERM:-dumb}" LANG="${LANG:-C}" ${NO_COLOR+NO_COLOR=1} \
  "$root/bin/orpheus" "$@"
