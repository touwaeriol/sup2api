#!/bin/bash
# One level of the full-chain load test on the running stack: k6 for RAMP +
# HOLD seconds with sampling and profiles, then the drain and the checks.
#
#   bash run.sh <label> <a|b|c|d|mock> <RPM>
#
# "mock" sends the same load straight to the mock: what the generator and the
# mock can do alone. RAMP, HOLD, TURNS, SESSION_GAP, BODY_BYTES, ... go to
# ../k6/chain.js. Results: ${OUT:-$LT_HOME/out}/<label>/, one line per level in
# ../levels.jsonl; report.py prints the table.
#
# CHAOS=term|kill ends node 2 CHAOS_AT seconds into the hold (default 20) with
# that signal and records whose slots remain, second by second (chaos.txt).
# PREFILL=<free slots> saturates scenario a first (prefill.sh).
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); . "$HERE/env.sh"
LABEL=${1:?label} SC=${2:?scenario} LEVEL=${3:?rpm}
K6=${K6:-$(command -v k6 || echo "$LT_HOME/bin/k6")}
RAMP=${RAMP:-20} HOLD=${HOLD:-60} PROFILE_S=${PROFILE_S:-15} DRAIN_MAX=${DRAIN_MAX:-150}
OUT=${OUT:-$LT_HOME/out}; O=$OUT/$LABEL; rm -rf "$O"; mkdir -p "$O"
export PGURL VALKEY_PORT MOCK_URL
CAP=$(jq -r '.concurrency // 4' "$RUN/fixture-$LT_DB.json"); USERS=$(jq -r '.users // 2000' "$RUN/fixture-$LT_DB.json")
[ "$SC" = d ] && CAP=100000 # its accounts are not capped (fixture_accounts.sql)
TARGETS=$NODE1,$NODE2; [ "$SC" = mock ] && TARGETS=$MOCK_URL

q -c "select pg_stat_statements_reset()" >/dev/null
vk CONFIG RESETSTAT >/dev/null; vk SLOWLOG RESET >/dev/null
curl -fsS -X DELETE "$MOCK_URL/__inflight"
ulimit -n "$(ulimit -Hn)"
[ -n "${PREFILL:-}" ] && bash "$HERE/prefill.sh" "$PREFILL"
START=$(q -c "select now()")
for n in 1 2; do wc -l < "$RUN/node$n.log" > "$O/.log$n"; done

NODES=$TARGETS SCENARIO=$([ "$SC" = mock ] && echo a || echo "$SC") RPM=$LEVEL RAMP=$RAMP HOLD=$HOLD USERS=$USERS OUT=$O/k6.json \
  "$K6" run -q --no-usage-report --include-system-env-vars "$HERE/../k6/chain.js" > "$O/k6.log" 2>&1 &
K6PID=$!
if [ -n "${CHAOS:-}" ]; then
  BOOT1=$(curl -fsS "$NODE1/healthz" | jq -r .boot_id) BOOT2=$(curl -fsS "$NODE2/healthz" | jq -r .boot_id)
  ( sleep $((RAMP + ${CHAOS_AT:-20})); sent=0
    while [ ! -f "$O/stop" ]; do
      echo "$(date +%T) node2 $(kill -0 "$(cat "$RUN/node2.pid")" 2>/dev/null && echo up || echo gone) $(vk EVAL "$(cat "$HERE/slots.lua")" 0 "$CAP" | sed "s/$BOOT1/node1/; s/$BOOT2/node2/")"
      [ $sent = 0 ] && { kill -"$(echo "$CHAOS" | tr a-z A-Z)" "$(cat "$RUN/node2.pid")"; echo "$(date +%T) sent $CHAOS"; sent=1; }
      sleep 1
    done > "$O/chaos.txt" ) &
  CP=$!
fi
args=(k6=$K6PID); for p in mock node1 node2 pg valkey; do args+=("$p=$(cat "$RUN/$p.pid")"); done
python3 "$HERE/sample.py" "$O/samples.jsonl" "$O/stop" "$CAP" "${args[@]}" 2> "$O/sample.err" &
SP=$!
if [ "$SC" != mock ]; then
  ( sleep $((RAMP + 10))
    curl -s -m 60 -o "$O/cpu1.pb.gz" "http://127.0.0.1:$PPROF1_PORT/debug/pprof/profile?seconds=$PROFILE_S"
    curl -s -m 20 -o "$O/goroutine1.txt" "http://127.0.0.1:$PPROF1_PORT/debug/pprof/goroutine?debug=1"
    curl -s -m 20 -o "$O/heap1.pb.gz" "http://127.0.0.1:$PPROF1_PORT/debug/pprof/heap"
    q -F' | ' -c "select wait_event_type, wait_event, count(*) from pg_stat_activity where state='active' and datname=current_database() group by 1,2 order by 3 desc" > "$O/pg_waits.txt" ) &
  PP=$!
fi
wait $K6PID; [ "$SC" != mock ] && wait $PP
vk --scan --pattern 'queue:*' > "$O/queue_left.txt"; [ -n "${PREFILL:-}" ] && bash "$HERE/prefill.sh" clear
vk INFO commandstats > "$O/valkey_commandstats.txt"; vk SLOWLOG GET 200 > "$O/valkey_slowlog.txt"; vk INFO > "$O/valkey_info.txt"
curl -s "$MOCK_URL/__inflight?cap=$CAP" > "$O/inflight.json"
q -F' | ' -c "select calls, round(total_exec_time::numeric) as total_ms, round(mean_exec_time::numeric, 3) as mean_ms, rows, left(regexp_replace(query, '\s+', ' ', 'g'), 140) from pg_stat_statements order by total_exec_time desc limit 25" > "$O/pg_statements.txt"

if [ "$SC" != mock ]; then
  # Drain: nothing pending and no new row for 3 s.
  T0=$(date +%s) last=-1 stable=0
  while [ $stable -lt 3 ] && [ $(($(date +%s) - T0)) -lt "$DRAIN_MAX" ]; do
    r=$(q -c "select count(*) filter (where billing_status in ('pending','failed')), count(*) from usage_logs where user_id between 900001 and 999999 and created_at >= '$START'")
    if [ "${r%%|*}" = 0 ] && [ "${r##*|}" = "$last" ]; then stable=$((stable + 1)); else stable=0; fi
    last=${r##*|}; sleep 1
  done
  echo $(($(date +%s) - T0 - 3)) > "$O/drain_s.txt"
  q -v start="$START" -v complete="$(jq '.complete // 0' "$O/k6.json")" -v gone="$(jq '(.status_0 // 0) + (.truncated // 0)' "$O/k6.json")" -f "$HERE/reconcile.sql" > "$O/reconcile.txt" 2>&1
  # A killed node's slots are reclaimed 15 s (liveness) + up to 30 s (interval) later.
  [ "${CHAOS:-}" = kill ] && sleep 45
  # Slots of every kind (account, model, API key) still held.
  vk --scan --pattern 'slot:*' --count 1000 > "$O/slots_left.txt"
  q -F' | ' -c "select success, status_code, error_type, sticky_hit, count(*), round(avg(latency_ms)), round(avg(attempts), 2) from usage_logs where user_id between 900001 and 999999 and created_at >= '$START' group by 1,2,3,4 order by 5 desc" > "$O/usage_by_status.txt"
  # "account queue" is the line of every wait; earlier cores log only granted ones.
  for n in 1 2; do tail -n +"$(($(cat "$O/.log$n") + 1))" "$RUN/node$n.log" | grep -aE '"gateway: (account queue|queued for account)"' | jq -r '[.request_id, .account, .outcome // "granted", .waited_ms, .ahead] | @csv'; done > "$O/waits.csv"
  q -v start="$START" -f "$HERE/waits.sql" < "$O/waits.csv" > "$O/waits.txt" 2>&1
  for n in 1 2; do tail -n +"$(($(cat "$O/.log$n") + 1))" "$RUN/node$n.log" | jq -r 'select(.level != "INFO" or (.msg | test("queued for account|account queue"))) | .level + " " + .msg + " " + ((.err // "") | tostring | .[0:120])' 2>/dev/null; done | sort | uniq -c | sort -rn | head -40 > "$O/node_warnings.txt"
fi
touch "$O/stop"; wait $SP; [ -n "${CHAOS:-}" ] && wait $CP; rm -f "$O/stop" "$O"/.log?
python3 "$HERE/report.py" --level "$O" "$LABEL" "$SC" "$CORE_BUILD" | tee -a "$OUT/levels.jsonl" | jq -r '"\(.label): \(.achieved_rpm) of \(.rpm) RPM, p99 added \(.added_p99) ms, status \(.status), ok=\(.checks_ok)"'
