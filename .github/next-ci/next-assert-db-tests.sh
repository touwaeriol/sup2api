#!/bin/sh
# next-assert-db-tests.sh
#
# Proves the database tests of next/server really run against the PostgreSQL
# service (AGENTS.md: no wall of SKIPs): runs one migration test verbosely
# and fails when it skipped or did not pass. Run from the repository root
# with TEST_DATABASE_URL set.
set -u

out=$(cd next/server && go test -count=1 -v -run '^TestCoreMigrationsApplyAndAreIdempotent$' ./internal/store/ 2>&1)
rc=$?
printf '%s\n' "$out"
[ "$rc" -eq 0 ] || exit 1
case $out in
  *'--- SKIP'*)
    echo "::error::the database tests skipped; the postgres service container did not reach the tests"
    exit 1
    ;;
esac
case $out in
  *'--- PASS'*) ;;
  *)
    echo "::error::TestCoreMigrationsApplyAndAreIdempotent neither passed nor failed; check the test selector"
    exit 1
    ;;
esac
