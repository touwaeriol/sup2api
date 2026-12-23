# Settings of the full-chain load test (../README.md section 5), sourced by the
# scripts here. Everything listens on loopback; every variable can be overridden.
LT_HOME=${LT_HOME:-$HOME/lt-chain}          # binaries, PostgreSQL data, logs: a real disk, not tmpfs
CORE_BUILD=${CORE_BUILD:-base}              # which build under $LT_HOME/build/<name> the nodes run
PG_PORT=${PG_PORT:-21432} VALKEY_PORT=${VALKEY_PORT:-21379} MOCK_PORT=${MOCK_PORT:-21080}
CORE1_PORT=${CORE1_PORT:-21081} CORE2_PORT=${CORE2_PORT:-21082}
PPROF1_PORT=${PPROF1_PORT:-21091} PPROF2_PORT=${PPROF2_PORT:-21092}
PG_BIN=${PG_BIN:-$HOME/.cache/sub2api-testpg/16.9.0/bin/bin}   # initdb and postgres of sdk/testpg
# The database is per build: another build may carry other migrations.
LT_DB=${LT_DB:-lt_$CORE_BUILD}
BUILD_DIR=$LT_HOME/build/$CORE_BUILD
RUN=$LT_HOME/run
PGURL=${PGURL:-postgres://postgres@127.0.0.1:$PG_PORT/$LT_DB?sslmode=disable}
MOCK_URL=http://127.0.0.1:$MOCK_PORT
NODE1=http://127.0.0.1:$CORE1_PORT NODE2=http://127.0.0.1:$CORE2_PORT
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
export TMPDIR=${LT_TMPDIR:-$LT_HOME/tmp}
q() { psql "$PGURL" -v ON_ERROR_STOP=1 -qAt "$@"; }
vk() { valkey-cli -h 127.0.0.1 -p "$VALKEY_PORT" "$@"; }
