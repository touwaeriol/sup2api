#!/bin/sh
# next-tune-pg.sh
#
# Tunes a disposable CI PostgreSQL service container for test throughput,
# matching the local embedded server in next/sdk/testpg/testpg.go (fsync off,
# synchronous_commit off, full_page_writes off). Run on the runner host before
# database tests start.
set -eu

cid=$(docker ps -q --filter publish=5432 | head -n1)
if [ -z "$cid" ]; then
  echo "::warning::next-tune-pg.sh: no container publishing port 5432 found; skipping PostgreSQL tuning" >&2
  exit 0
fi

# Feed statements via stdin (not a single multi-statement -c) because psql
# sends a multi-statement -c as one protocol query wrapped in an implicit
# transaction block, and ALTER SYSTEM cannot run inside a transaction block.
docker exec -i "$cid" psql -U postgres -d postgres -v ON_ERROR_STOP=1 -q <<'SQL' >/dev/null
ALTER SYSTEM SET fsync = 'off';
ALTER SYSTEM SET synchronous_commit = 'off';
ALTER SYSTEM SET full_page_writes = 'off';
ALTER SYSTEM SET autovacuum = 'off';
ALTER SYSTEM SET checkpoint_timeout = '30min';
ALTER SYSTEM SET max_wal_size = '512MB';
SELECT pg_reload_conf();
SQL

i=0
fsync=''
while [ "$i" -lt 20 ]; do
  fsync=$(docker exec "$cid" psql -U postgres -d postgres -Atc "SHOW fsync")
  [ "$fsync" = "off" ] && break
  i=$((i + 1))
  sleep 0.1
done
if [ "$fsync" != "off" ]; then
  echo "::error::next-tune-pg.sh: expected fsync=off after reload, got '$fsync'" >&2
  exit 1
fi
echo "PostgreSQL container $cid tuned (fsync=off, synchronous_commit=off, full_page_writes=off, autovacuum=off)"
