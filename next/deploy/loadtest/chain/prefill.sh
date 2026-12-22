#!/bin/bash
# Saturates scenario A without tens of thousands of real requests: fills the
# slots of its accounts with members of node 1's boot id (so nothing reclaims
# them) except one slot each on <free> accounts spread evenly. They expire
# after 5 minutes, or with "prefill.sh clear".
#   bash prefill.sh <free slots> | clear
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd); . "$HERE/env.sh"
CAP=$(jq -r .concurrency "$RUN/fixture-$LT_DB.json")
ids() { q -c "select a.id from accounts a join account_groups g on g.account_id = a.id where g.group_id = 910001 order by 1"; }
if [ "$1" = clear ]; then
  ids | awk -v c="$CAP" -v b=. '{printf "ZREM slot:account:%s", $1; for (i = 0; i < c; i++) printf " %s", "BOOT:prefill:" i; print ""}' |
    sed "s/BOOT/$(curl -fsS "$NODE1/healthz" | jq -r .boot_id)/g" | vk > /dev/null
  exit
fi
BOOT=$(curl -fsS "$NODE1/healthz" | jq -r .boot_id) T=$((($(date +%s) + 300) * 1000))
N=$(ids | wc -l)
ids | awk -v c="$CAP" -v f="$1" -v n="$N" -v b="$BOOT" -v t="$T" '{
  m = c - (int(NR * f / n) > int((NR - 1) * f / n)); if (m == 0) next
  printf "ZADD slot:account:%s", $1; for (i = 0; i < m; i++) printf " %s %s:prefill:%d", t, b, i; print ""; print "PEXPIRE slot:account:" $1 " 300000"}' | vk > /dev/null
echo "prefilled $N accounts, $1 slots free"
