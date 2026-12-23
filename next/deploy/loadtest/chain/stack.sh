#!/bin/bash
# The stack of the full-chain load test on this machine: PostgreSQL 16,
# Valkey, the mock upstream and two core nodes, all on loopback.
#
#   CORE_BUILD=<name of build.sh> bash stack.sh up | nodes | down | status
#
# up starts what is not running and the nodes; nodes restarts only the two
# nodes (a CORE_BUILD to compare, or a clean state); down stops everything it
# started. Data stays in $LT_HOME. VALKEY_ARGS adds options to valkey-server
# (split on spaces, e.g. "--io-threads 4"); it applies when up starts it.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); . "$HERE/env.sh"
mkdir -p "$RUN" "$TMPDIR"

pid() { cat "$RUN/$1.pid" 2>/dev/null || true; }
alive() { local p; p=$(pid "$1"); [ -n "$p" ] && kill -0 "$p" 2>/dev/null; }
spawn() { # <name> <command...>: in the background, its own session, logged
  local n=$1; shift
  setsid "$@" >> "$RUN/$n.log" 2>&1 < /dev/null &
  echo $! > "$RUN/$n.pid"
}
halt() { # <name> [signal]
  alive "$1" || { rm -f "$RUN/$1.pid"; return 0; }
  kill -"${2:-TERM}" "$(pid "$1")"
  for _ in $(seq 300); do alive "$1" || break; sleep 0.2; done
  alive "$1" && kill -KILL "$(pid "$1")"
  rm -f "$RUN/$1.pid"
}
waitfor() { # <what> <command...>
  local w=$1; shift
  for _ in $(seq 300); do "$@" >/dev/null 2>&1 && return 0; sleep 0.3; done
  echo "$w did not come up; see $RUN" >&2; exit 1
}

secret() { [ -f "$RUN/$1" ] || (umask 077; head -c "$2" /dev/urandom | base64 -w0 > "$RUN/$1"); cat "$RUN/$1"; }

node() { # <n> <port> <pprof port>
  mkdir -p "$RUN/node$1/plugins-$CORE_BUILD" "$RUN/blobs-$CORE_BUILD"
  # The package blobs serve one node only without the gateway shell: share them.
  ln -sfn "$RUN/blobs-$CORE_BUILD" "$RUN/node$1/plugins-$CORE_BUILD/blobs"
  # One pool of plugin processes per node, no sandbox (it needs root).
  spawn "node$1" env NODE_ID="lt-node-$1" SUB2API_HTTP_ADDR="127.0.0.1:$2" LT_PPROF_ADDR="127.0.0.1:$3" \
    DATABASE_URL="$PGURL" REDIS_URL="redis://127.0.0.1:$VALKEY_PORT/0" \
    SUB2API_MASTER_KEY="$(secret master.key 32)" SUB2API_BOOTSTRAP_ADMIN_EMAIL=admin@sub2api.localhost \
    SUB2API_BOOTSTRAP_ADMIN_PASSWORD="$(secret admin.pass 18)" \
    SUB2API_PLUGIN_DIR="$RUN/node$1/plugins-$CORE_BUILD" SUB2API_PLUGIN_RUN_DIR="$RUN/n$1r" SUB2API_BUILTIN_PLUGIN_DIR="$BUILD_DIR/builtin" \
    SUB2API_PLUGIN_DEV_MODE=true SUB2API_PLUGIN_STRICT_NETWORK=false SUB2API_PLUGIN_SECCOMP=false SUB2API_PLUGIN_LANDLOCK=false \
    SUB2API_GATEWAY_ALLOW_PRIVATE_UPSTREAM=true SUB2API_SHUTDOWN_DELAY=0s \
    SUB2API_PG_MAX_CONNS="${SUB2API_PG_MAX_CONNS:-32}" SUB2API_BILLING_WORKERS="${SUB2API_BILLING_WORKERS:-16}" \
    SUB2API_LOG_LEVEL="${SUB2API_LOG_LEVEL:-info}" "$BUILD_DIR/sub2api"
}
stop_nodes() {
  halt node1; halt node2
  # A core killed with -9 (run.sh CHAOS=kill) leaves its plugin process behind.
  pkill -f "^$RUN/node[12]/plugins-" || true
}
nodes() {
  stop_nodes
  [ "$(psql "${PGURL/\/$LT_DB\?//postgres?}" -qAtc "select 1 from pg_database where datname='$LT_DB'")" = 1 ] ||
    psql "${PGURL/\/$LT_DB\?//postgres?}" -qc "create database $LT_DB"
  # Cooldowns, sessions, bindings and slots of an earlier build or run.
  vk FLUSHALL >/dev/null
  node 1 "$CORE1_PORT" "$PPROF1_PORT"; waitfor "node 1" curl -fsS "$NODE1/healthz"   # migrates
  node 2 "$CORE2_PORT" "$PPROF2_PORT"; waitfor "node 2" curl -fsS "$NODE2/healthz"
  q -c "create extension if not exists pg_stat_statements"
  echo "$CORE_BUILD" > "$RUN/core_build"
}

case ${1:-status} in
up)
  if [ ! -d "$LT_HOME/pgdata" ]; then
    "$PG_BIN/initdb" -D "$LT_HOME/pgdata" -U postgres -A trust -E UTF8 --locale=C > "$RUN/initdb.log"
    cat >> "$LT_HOME/pgdata/postgresql.conf" <<CONF
listen_addresses = '127.0.0.1'
unix_socket_directories = ''
max_connections = 300
shared_buffers = 2GB
max_wal_size = 8GB
fsync = on
synchronous_commit = on
shared_preload_libraries = 'pg_stat_statements'
track_io_timing = on
track_wal_io_timing = on
CONF
  fi
  alive pg || { spawn pg "$PG_BIN/postgres" -D "$LT_HOME/pgdata" -p "$PG_PORT"; waitfor PostgreSQL psql "${PGURL/\/$LT_DB\?//postgres?}" -c 'select 1'; }
  alive valkey || { spawn valkey valkey-server --port "$VALKEY_PORT" --bind 127.0.0.1 --save '' --appendonly no --slowlog-log-slower-than "${SLOWLOG_US:-5000}" --slowlog-max-len 1024 ${VALKEY_ARGS:-}; waitfor Valkey valkey-cli -p "$VALKEY_PORT" ping; }
  alive mock || { MOCK_ADDR=127.0.0.1:$MOCK_PORT spawn mock "$LT_HOME/bin/mock-upstream"; waitfor mock curl -fsS "$MOCK_URL/healthz"; }
  nodes ;;
nodes) nodes ;;
down) stop_nodes; for p in mock valkey; do halt $p; done; halt pg INT ;;
status) ;;
*) echo "usage: stack.sh up|nodes|down|status" >&2; exit 2 ;;
esac
for p in pg valkey mock node1 node2; do printf '%-7s %s\n' $p "$(alive $p && echo "up, pid $(pid $p)" || echo down)"; done
