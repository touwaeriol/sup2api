#!/bin/sh
# next-check-plugins.sh [<plugin dir>...]
#
# Runs .github/next-ci/next-check-module.sh across every plugin Go module under
# next/plugins/*/go.mod (or the given plugin directories). Modules run in a
# small worker pool (NEXT_PLUGIN_JOBS, default 3; next-parallel.sh) with
# next/plugins/moderation scheduled first because its suite is over half of
# the serial total; each module's output is buffered and printed in its own
# ::group:: block so logs never interleave.
set -u
# shellcheck source=.github/next-ci/next-parallel.sh
. .github/next-ci/next-parallel.sh

if [ "$#" -eq 0 ]; then
  if [ -f next/plugins/moderation/go.mod ]; then
    set -- next/plugins/moderation
  fi
  for mod in next/plugins/*/go.mod; do
    [ -f "$mod" ] || continue
    dir=${mod%/go.mod}
    [ "$dir" = "next/plugins/moderation" ] && continue
    set -- "$@" "$dir"
  done
fi

if [ "$#" -eq 0 ]; then
  echo "::error::no plugin modules found under next/plugins" >&2
  exit 1
fi

# check_module <dir>: in the pool each module builds with -p=2 so the workers
# share the runner's cores instead of oversubscribing them.
check_module() {
  if [ -n "${NEXT_PARALLEL_POOLED:-}" ]; then
    GOFLAGS="${GOFLAGS:-} -p=2" sh .github/next-ci/next-check-module.sh "$1"
  else
    sh .github/next-ci/next-check-module.sh "$1"
  fi
}

jobs=${NEXT_PLUGIN_JOBS:-3}
case "$jobs" in
  ''|*[!0-9]*|0) jobs=3 ;;
esac
next_parallel "$jobs" 'plugin module' check_module "$@"
