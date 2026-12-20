#!/bin/sh
# next-parallel.sh: a small worker pool for the next/ CI scripts. Source it,
# then call
#
#   next_parallel <jobs> <noun> <fn> <item>...
#
# <fn> is a shell function run once per item as `<fn> <item>` in a subshell
# (so it may cd). One item runs directly with its output streamed; more items
# run in <jobs> workers (capped at the item count) that claim items with an
# atomic mkdir, each item's output buffered to its own log and printed in
# order inside a ::group::<item> block so logs never interleave. Inside a
# worker NEXT_PARALLEL_POOLED=1 is set, so <fn> can throttle itself.
#
# Returns 0 when every item succeeded; otherwise prints
# "::error::failing <noun>s: <items>" and exits 1. <noun> also names the
# summary line ("checked N <noun>(s)").

next_parallel() {
  np_jobs=$1 np_noun=$2 np_fn=$3
  shift 3
  if [ "$#" -eq 0 ]; then
    echo "::error::no ${np_noun}s to check" >&2
    exit 1
  fi

  if [ "$#" -eq 1 ]; then
    echo "::group::$1"
    if ("$np_fn" "$1"); then
      echo "$1: ok"
      echo "::endgroup::"
      echo "checked 1 $np_noun(s)"
      return 0
    fi
    echo "::endgroup::"
    echo "::error::failing ${np_noun}s: $1" >&2
    exit 1
  fi

  case "$np_jobs" in
    ''|*[!0-9]*|0) np_jobs=1 ;;
  esac
  [ "$np_jobs" -gt "$#" ] && np_jobs=$#

  np_tmp=$(mktemp -d) || exit 1
  trap 'rm -rf "$np_tmp"; exit 130' INT TERM
  trap 'rm -rf "$np_tmp"' EXIT

  np_total=0
  for np_item in "$@"; do
    np_total=$((np_total + 1))
    printf '%s\n' "$np_item" >> "$np_tmp/list"
  done

  np_w=1
  while [ "$np_w" -le "$np_jobs" ]; do
    np_worker &
    np_w=$((np_w + 1))
  done
  wait

  np_failed=''
  np_i=1
  while [ "$np_i" -le "$np_total" ]; do
    np_item=$(sed -n "${np_i}p" "$np_tmp/list")
    echo "::group::$np_item"
    [ -f "$np_tmp/$np_i.log" ] && cat "$np_tmp/$np_i.log"
    np_rc=1
    [ -f "$np_tmp/$np_i.rc" ] && np_rc=$(cat "$np_tmp/$np_i.rc")
    if [ "$np_rc" = 0 ]; then
      echo "$np_item: ok"
    else
      np_failed="$np_failed $np_item"
    fi
    echo "::endgroup::"
    np_i=$((np_i + 1))
  done

  echo "checked $np_total $np_noun(s) (workers: $np_jobs)"
  if [ -n "$np_failed" ]; then
    echo "::error::failing ${np_noun}s:$np_failed" >&2
    exit 1
  fi
}

# np_worker: claims items until none is left (run in the background).
np_worker() {
  NEXT_PARALLEL_POOLED=1
  export NEXT_PARALLEL_POOLED
  i=1
  while [ "$i" -le "$np_total" ]; do
    if mkdir "$np_tmp/claim.$i" 2>/dev/null; then
      item=$(sed -n "${i}p" "$np_tmp/list")
      if ("$np_fn" "$item") >"$np_tmp/$i.log" 2>&1; then
        echo 0 >"$np_tmp/$i.rc"
      else
        echo 1 >"$np_tmp/$i.rc"
      fi
    fi
    i=$((i + 1))
  done
}
