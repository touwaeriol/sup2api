#!/bin/sh
# package-plugin.sh <tag> <outdir> <os/arch>...
# SHARED_ONLY=1 package-plugin.sh <tag> <outdir>
# SHARED_TAR=<tar> package-plugin.sh <tag> <outdir> <os/arch>...
#
# Packs the plugin a release tag names, for its GitHub release (CONTRACTS
# §135): tag plugin-<key>-v<version>, where <key> is a next/plugins/*/
# manifest's key and <version> its manifest version. A store version has a
# package per platform: for each platform given (at least one, e.g.
# linux/amd64; the store platforms are `sub2api-plugin platforms`) it writes
# <outdir>/<key>-<version>-<os>-<arch>.s2plugin (with source.json) and prints
# its path, one per line.
#
# Everything but runtimes/ (manifest, migrations, UI, source.json) is packed
# once (pack --shared-only) and every platform package is made from it (pack
# --shared), so the packages share one shared digest; `sub2api-plugin
# compare` checks that at the end. The release workflow splits the two:
# SHARED_ONLY=1 writes only <outdir>/<key>-<version>-shared.tar and prints
# its path (one job; it takes no platform), and SHARED_TAR=<that tar> makes
# the platform packages from it instead of packing the shared files again
# (a job per platform, on a runner of that platform; no UI gate and no db
# check: they ran in the shared job). Appending a platform to a published
# version takes SHARED_TAR from the release's own -shared.tar asset.
#
# The packages are not signed: an install from the store trusts the index's
# sha256 and publisher, not a signature (CONTRACTS §136). A native UI goes
# through next CI's gate first (next-check-plugin-ui.sh: typecheck, test,
# build; next/web must be installed). pack --shared-only compares the GORM
# models with migrations/ on TEST_DATABASE_URL.
#
# Exec helpers (hostPermissions exec, scope.binaries): codex and grok_build
# build theirs with docker buildx for the platform packed, unless
# CODEX_CLI_BINS_DIR / GROK_CLI_BINS_DIR hold them prebuilt; any other plugin
# takes them from EXEC_HELPERS_DIR. A bins directory holds
# <os>_<arch>/<binary> (buildx's multi-platform layout).
# Run from the repository root.
set -eu
SHARED_ONLY=${SHARED_ONLY:-}
SHARED_TAR=${SHARED_TAR:-}
if [ -n "$SHARED_ONLY" ] && [ -n "$SHARED_TAR" ]; then
  echo "package-plugin.sh: SHARED_ONLY and SHARED_TAR exclude each other" >&2
  exit 2
fi
if { [ -n "$SHARED_ONLY" ] && [ $# -ne 2 ]; } || { [ -z "$SHARED_ONLY" ] && [ $# -lt 3 ]; }; then
  echo "usage: package-plugin.sh <tag> <outdir> <os/arch>... (at least one platform; SHARED_ONLY=1: no platform)" >&2
  sed -n '2,36p' "$0" >&2
  exit 2
fi
if [ -n "$SHARED_TAR" ] && [ ! -f "$SHARED_TAR" ]; then
  echo "::error::SHARED_TAR $SHARED_TAR is not a file" >&2
  exit 1
fi
TAG=$1
OUT=$2
shift 2

rest=${TAG#plugin-}
key=${rest%-v*}
ver=${rest##*-v}
if [ "$rest" = "$TAG" ] || [ -z "$key" ] || [ "$key-v$ver" != "$rest" ]; then
  echo "::error::tag $TAG is not plugin-<key>-v<version>" >&2
  exit 1
fi

# plugin_dir prints the next/plugins directory whose manifest key is $key.
plugin_dir() {
  for m in next/plugins/*/manifest.json; do
    if [ "$(jq -r .key "$m")" = "$key" ]; then dirname "$m"; return 0; fi
  done
  return 1
}
dir=$(plugin_dir) || { echo "::error::no plugin with key $key under next/plugins" >&2; exit 1; }
have=$(jq -r .version "$dir/manifest.json")
if [ "$have" != "$ver" ]; then
  echo "::error::tag $TAG names version $ver, $dir/manifest.json has $have" >&2
  exit 1
fi

if [ -z "$SHARED_TAR" ] && [ "${SKIP_UI_CHECK:-0}" != "1" ] && [ -f "$dir/ui/native/package.json" ]; then
  sh .github/next-ci/next-check-plugin-ui.sh "$dir/ui/native" >&2
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM
if [ -n "${SUB2API_PLUGIN_BIN:-}" ] && [ -x "$SUB2API_PLUGIN_BIN" ]; then
  cli=$SUB2API_PLUGIN_BIN
else
  cli="$work/sub2api-plugin"
  (cd next/tools/sub2api-plugin && CGO_ENABLED=0 go build -trimpath -o "$cli" .)
fi

# stage_helper <stage_dir> <os/arch> <bin_name> <bins_dir>
# copies <bins_dir>/<os>_<arch>[_*]/<bin_name> into the stage's runtimes/.
stage_helper() {
  stage_dir=$1; plat=$2; bin_name=$3; bins_dir=$4
  sub=$(printf '%s' "$plat" | tr / _)
  src="$bins_dir/$sub/$bin_name"
  if [ ! -f "$src" ]; then
    for cand in "$bins_dir/${sub}"_*/"$bin_name"; do
      if [ -f "$cand" ]; then src=$cand; break; fi
    done
  fi
  if [ ! -f "$src" ]; then
    echo "::error::missing $plat helper binary $bin_name under $bins_dir" >&2
    exit 1
  fi
  sh .github/next-ci/next-check-static-tls.sh "$src" >&2
  dest="$stage_dir/runtimes/$(printf '%s' "$plat" | tr / -)"
  mkdir -p "$dest"
  cp "$src" "$dest/$bin_name"
  chmod 0755 "$dest/$bin_name"
}

# buildx_helper <target> <os/arch>: builds a Dockerfile helper stage for one
# platform into $work/<target>/<os>_<arch>/ and prints the bins directory.
buildx_helper() {
  target=$1; plat=$2
  bins_dir="$work/$target"
  echo "==> building $target ($plat)" >&2
  set -- --platform "$plat" --target "$target" \
    --output "type=local,dest=$bins_dir/$(printf '%s' "$plat" | tr / _)"
  # The GitHub Actions cache only speeds builds up: ignore-error=true keeps a
  # failing cache backend from failing the release.
  if [ "${BUILDX_GHA_CACHE:-0}" = "1" ]; then
    scope="plugin-helper-${target}-$(printf '%s' "$plat" | tr / -)"
    set -- "$@" \
      --cache-from "type=gha,scope=$scope" \
      --cache-to "type=gha,mode=max,ignore-error=true,scope=$scope"
  fi
  docker buildx build "$@" -f next/Dockerfile next >&2
  printf '%s\n' "$bins_dir"
}

# stage_helpers <stage_dir> <os/arch>: the plugin's exec helpers.
stage_helpers() {
  stage_dir=$1; plat=$2
  case "$key" in
    codex|grok_build)
      if [ "$key" = codex ]; then
        bin=sub2api-codex-cli; target=codex-cli-bins; bins_dir=${CODEX_CLI_BINS_DIR:-}
      else
        bin=sub2api-grok-cli; target=grok-cli-bins; bins_dir=${GROK_CLI_BINS_DIR:-}
      fi
      if [ -z "$bins_dir" ]; then
        bins_dir=$(buildx_helper "$target" "$plat") || exit 1
      fi
      stage_helper "$stage_dir" "$plat" "$bin" "$bins_dir"
      ;;
    *)
      if [ -z "${EXEC_HELPERS_DIR:-}" ]; then
        echo "::error::plugin $key declares exec host permission; set EXEC_HELPERS_DIR or add a buildx rule in package-plugin.sh" >&2
        exit 1
      fi
      for tmpl in $(jq -r '.hostPermissions[]? | select(.id == "exec") | .scope.binaries[]?' "$dir/manifest.json"); do
        stage_helper "$stage_dir" "$plat" "$(basename "$tmpl")" "$EXEC_HELPERS_DIR"
      done
      ;;
  esac
}

has_exec=$(jq -r '[.hostPermissions[]? | select(.id == "exec")] | length > 0' "$dir/manifest.json")
mkdir -p "$OUT"
if [ -n "$SHARED_ONLY" ]; then
  echo "==> packing $key $ver shared files" >&2
  "$cli" pack --dir "$dir" --shared-only --out-dir "$OUT"
  exit 0
fi
if [ -n "$SHARED_TAR" ]; then
  shared=$SHARED_TAR
else
  shared="$work/$key-$ver-shared.tar"
  echo "==> packing $key $ver shared files" >&2
  "$cli" pack --dir "$dir" --shared-only --out "$shared" >&2
fi

pkgs=
for plat in "$@"; do
  stage="$work/stage-$(printf '%s' "$plat" | tr / -)"
  echo "==> building $key $ver runtimes ($plat)" >&2
  "$cli" build --dir "$dir" --out "$stage" --platforms "$plat" >&2
  if [ "$has_exec" = true ]; then
    stage_helpers "$stage" "$plat"
  fi
  pkg=$("$cli" pack --dir "$dir" --shared "$shared" --runtimes "$stage" --platform "$plat" \
    --out-dir "$OUT" --require-exec-helpers)
  pkgs="$pkgs $pkg"
  printf '%s\n' "$pkg"
done
# shellcheck disable=SC2086 # package paths carry no spaces
"$cli" compare $pkgs >&2
