#!/bin/sh
# next-trim-gocache.sh <mark|trim> <mark-file>
#
# Bounds Go's build cache (GOCACHE) to the entries actually touched during the
# current CI job, so stale leftovers from earlier commits restored via
# actions/cache restore-keys never snowball into multi-gigabyte archives.
#
# Go refreshes an entry's mtime when it uses the entry, but only when that
# mtime is more than an hour old (cmd/go/internal/cache mtimeInterval = 1h).
# A cache saved less than an hour ago and restored now keeps its saved mtimes
# on every hit, so `find ! -newer <mark>` would delete entries this build just
# used. `mark` therefore first moves every entry's mtime two hours back, which
# makes Go refresh each entry it uses past the marker. It must not go further
# back: Go's own Cache.Trim deletes entries unused for 5 days (trimLimit), so
# an epoch mtime would empty the cache on the first build.
#
#   mark  backdate the restored entries, then create <mark-file>
#   trim  delete the entries not used since <mark-file> (run before saving)
set -eu

cmd=${1:-}
mark=${2:-}
if [ -z "$cmd" ] || [ -z "$mark" ]; then
  echo "usage: $0 <mark|trim> <mark-file>" >&2
  exit 2
fi

# stamp <epoch seconds>: the time as touch -t wants it (GNU or BSD date).
stamp() {
  date -u -d "@$1" +%Y%m%d%H%M.%S 2>/dev/null || date -u -r "$1" +%Y%m%d%H%M.%S
}

case "$cmd" in
  mark)
    dir=$(go env GOCACHE 2>/dev/null || true)
    if [ -n "$dir" ] && [ -d "$dir" ]; then
      ts=$(stamp $(($(date +%s) - 7200)))
      TZ=UTC0 find "$dir" -type f ! -name 'trim.txt' ! -name 'README' -exec touch -m -t "$ts" {} +
    fi
    mkdir -p "$(dirname "$mark")"
    : > "$mark"
    # Ensure subsequent Go cache hits/writes get a strictly newer mtime even on
    # coarse filesystem timestamp granularity.
    sleep 1
    ;;
  trim)
    if [ ! -f "$mark" ]; then
      echo "next-trim-gocache.sh: marker $mark not found; skipping trim"
      exit 0
    fi
    dir=$(go env GOCACHE)
    if [ -z "$dir" ] || [ ! -d "$dir" ]; then
      exit 0
    fi
    before=$(du -sm "$dir" | awk '{print $1}')
    find "$dir" -type f ! -newer "$mark" ! -name 'trim.txt' ! -name 'README' -delete
    after=$(du -sm "$dir" | awk '{print $1}')
    echo "GOCACHE ($dir) trimmed: ${before} MiB -> ${after} MiB"
    ;;
  *)
    echo "unknown subcommand: $cmd (want mark or trim)" >&2
    exit 2
    ;;
esac
