#!/bin/sh
# next-check-govulncheck.sh
#
# Runs `govulncheck ./...` over every module of the next/ workspace (the use
# directives of next/go.work) in a 4-worker pool (NEXT_GOVULNCHECK_JOBS;
# next-parallel.sh), each module's report in its own ::group::. Exits non-zero
# when any module reports a vulnerability or fails. Run from the repository
# root with govulncheck on PATH.
set -u
# shellcheck source=.github/next-ci/next-parallel.sh
. .github/next-ci/next-parallel.sh

modules=$(awk '/^use \(/ { inuse = 1; next } inuse && /^\)/ { inuse = 0 } inuse && NF { print $1 } /^use [^(]/ { print $2 }' next/go.work)
if [ -z "$modules" ]; then
  echo "::error::no modules found in next/go.work" >&2
  exit 1
fi
set --
for mod in $modules; do
  set -- "$@" "next/${mod#./}"
done

scan() {
  cd "$1" && govulncheck ./...
}

jobs=${NEXT_GOVULNCHECK_JOBS:-4}
case "$jobs" in
  ''|*[!0-9]*|0) jobs=4 ;;
esac
next_parallel "$jobs" 'module' scan "$@"
