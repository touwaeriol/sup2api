#!/bin/bash
# What one request costs Valkey on an otherwise idle stack: N requests of each
# kind one after another in scenario $1, the main thread's CPU and the commands
# per request. This splits what a level of run.sh only shows as a sum.
#
#   bash probe.sh <a|b|c|d> [N]
#   bash probe.sh full [N]     scenario a with every account full: a request no
#                              account takes (429), after a prefill of all slots
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); . "$HERE/env.sh"
SC=${1:?scenario} N=${2:-50}; FULL=; [ "$SC" = full ] && SC=a FULL=1; KEY=sk-s2a-lt$SC$(printf %037d 1); SALT=$(date +%s%N)
cpu() { vk INFO cpu | tr -d '\r' | awk -F: '/used_cpu_(user|sys)_main_thread/ {s += $2} END {printf "%.6f", s * 1000}'; }
send() { # <metadata json>
  curl -sS -o /dev/null -w '%{time_total}\n' "$NODE1/v1/messages" -H "x-api-key: $KEY" -H 'content-type: application/json' \
    -d "{\"model\":\"claude-loadtest\",\"max_tokens\":64,\"metadata\":$1,\"messages\":[{\"role\":\"user\",\"content\":\"probe\"}]}"
}
measure() { # <name> <session name, %d = the request, or "">
  local a b i
  vk CONFIG RESETSTAT > /dev/null; a=$(cpu)
  for i in $(seq "$N"); do
    if [ -n "$2" ]; then send "{\"user_id\":\"$(printf "$2" "$i")\"}"; else send '{}'; fi
  done | sort -n | awk -v n="$1" '{t[NR]=$1*1000} END {printf "%-28s median %.1f ms, ", n, t[int((NR+1)/2)]}'
  b=$(cpu)
  awk -v a="$a" -v b="$b" -v n="$N" 'BEGIN {printf "Valkey %.2f ms CPU per request; ", (b - a) / n}'
  vk INFO commandstats | tr -d '\r' | sed 's/cmdstat_\([a-z_|]*\):calls=\([0-9]*\),usec=\([0-9]*\).*/\1 \2 \3/' | sort -k3 -rn | awk -v n="$N" 'NF == 3 && c++ < 5 {printf "%s %.0f× %.2f ms  ", $1, $2 / n, $3 / n / 1000} END {print ""}'
}
if [ -n "$FULL" ]; then
  send '{}' > /dev/null; bash "$HERE/prefill.sh" 0; measure "refused, no session" ""; bash "$HERE/prefill.sh" clear; exit
fi
send '{}' > /dev/null; send "{\"user_id\":\"$SALT-bound\"}" > /dev/null
measure "session with a binding" "$SALT-bound"
measure "no session" ""
measure "first request of a session" "$SALT-%d"
