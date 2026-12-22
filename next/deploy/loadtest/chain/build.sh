#!/bin/bash
# Builds what one side of a comparison runs, from any checkout of the
# repository, into $LT_HOME/build/<name>: the core (with a pprof listener added
# by an overlay, nothing else changed) and the signed anthropic plugin package.
# The mock always comes from this checkout, so both sides meet the same one.
#
#   bash build.sh <name> [<path to the checkout's next/>]
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
NAME=${1:?name}; NEXT=$(cd "${2:-$HERE/../../..}" && pwd)
CORE_BUILD=$NAME; . "$HERE/env.sh"
O=$BUILD_DIR; mkdir -p "$O/builtin" "$O/plugin" "$LT_HOME/bin" "$TMPDIR"
export GOFLAGS="-buildvcs=false ${GOFLAGS:-}" CGO_ENABLED=0
printf '{"Replace":{"%s":"%s"}}' "$NEXT/server/cmd/sub2api/zz_loadtest_pprof.go" "$HERE/pprof.go.txt" > "$O/overlay.json"
(cd "$NEXT/server" && go build -overlay "$O/overlay.json" -o "$O/sub2api" ./cmd/sub2api)
(cd "$NEXT/tools/sub2api-plugin" && go build -o "$O/sub2api-plugin" .)
(cd "$HERE/../../mock-upstream" && go build -o "$LT_HOME/bin/mock-upstream" .)
[ -f "$O/keys/lt.key" ] || "$O/sub2api-plugin" keygen --key-id lt --out "$O/keys" >/dev/null
rm -f "$O"/builtin/*.s2plugin
# The core refuses a package without its declared UI; the console is not under test.
mkdir -p "$O/overlay/ui/native"; echo 'export {}' > "$O/overlay/ui/native/entry.js"
cd "$NEXT"
"$O/sub2api-plugin" build --dir plugins/anthropic --out "$O/plugin" --platforms linux/amd64
"$O/sub2api-plugin" pack --dir plugins/anthropic --runtimes "$O/plugin" --overlay "$O/overlay" --allow-missing-ui --skip-db-check --platform linux/amd64 --out "$O/builtin/anthropic.s2plugin"
"$O/sub2api-plugin" sign --key "$O/keys/lt.key" --key-id lt --publisher sub2api "$O/builtin/anthropic.s2plugin"
cp "$O/keys/lt.pub" "$O/builtin/trust.pub"; echo lt > "$O/builtin/trust.keyid"
git -C "$NEXT" log -1 --format='%H %cs %s' > "$O/commit.txt"
git -C "$NEXT" status --short -- server runtime-contract sdk plugins/anthropic >> "$O/commit.txt"
echo "built $NAME: $(cat "$O/commit.txt")"
