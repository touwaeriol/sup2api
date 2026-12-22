#!/bin/bash
# Runs the same levels on two builds back to back, changing builds at every
# level so that what else the machine does falls on both; the stack must be up
# and fixture.sh done for each (their databases are separate). Results:
# $LT_HOME/out-<build>/, labels <scenario>-<rpm>-<suffix>.
#
#   bash compare.sh <build 1> <build 2> <suffix> "a 1000" "b 20000" ...
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ONE=$1 TWO=$2 SUFFIX=$3; shift 3
for step in "$@"; do
  read -r sc rpm <<< "$step"
  for b in "$ONE" "$TWO"; do
    export CORE_BUILD=$b
    . "$HERE/env.sh"
    bash "$HERE/stack.sh" nodes > /dev/null 2>&1
    echo -n "$b "
    # Waits last up to 120 s, and hold their connection.
    if [ "$sc" = c ]; then export TIMEOUT=${C_TIMEOUT:-130} MAX_VUS=${C_MAX_VUS:-8000}; else unset TIMEOUT MAX_VUS; fi
    OUT=$LT_HOME/out-$b bash "$HERE/run.sh" "$sc-$rpm-$SUFFIX" "$sc" "$rpm"
  done
done
