#!/bin/sh
# Builds, packs and signs every plugin under next/plugins and writes a local
# market: the packages and their index.json (CONTRACTS §135).
# POSIX sh; run from anywhere.
#
# Usage: build-demo.sh <outdir> <keydir> <keyid> [publisher]
#
#   <keydir>/<keyid>.key must exist (create it once with
#   `sub2api-plugin keygen --key-id <keyid> --out <keydir>`); it is reused,
#   never regenerated. It signs the packages (built-in and uploaded packages
#   are still verified by signature; the market index is not signed).
#   Every plugin with a native UI needs its ui/native/dist first
#   (deploy/docker/build-ui.sh builds them all); pack refuses a missing one.
#
# Output:
#   <outdir>/<key>-<version>.s2plugin for every next/plugins/<name> that has a
#     manifest.json -- the list is DISCOVERED, not enumerated here, so a new
#     plugin lands in the market with no change to this script. Each carries
#     every platform built (pack --all-platforms; PLATFORMS below): these are
#     the built-in packages too (deploy/docker/build-go.sh), not store
#     packages, which carry one platform each (.github/plugin-release),
#   <outdir>/anthropic-0.6.4-test.s2plugin, dynweight-0.9.4-test.s2plugin
#     (upgrade test fixtures),
#   <outdir>/index.json  index v2 of the packages above, built from a
#     temporary registry (publisher trust official, relative package urls),
#   <outdir>/test/guard-<version>-test.s2plugin  (guardtest build, not indexed)
#
#   Which plugins are *built into the image* is a separate, deliberate
#   deployment decision and stays an explicit list: BUILTIN_PLUGINS in
#   deploy/docker/build-go.sh. Being in the market is not being built in.
#
# Environment:
#   SUB2API_PLUGIN      CLI to use (default: sub2api-plugin on PATH, else built
#                       from tools/sub2api-plugin into a temp dir).
#   PLUGINS=...         space separated plugin names to package instead of every
#                       plugins/*/manifest.json (debugging / partial rebuilds).
#   PLATFORMS=...       override target platforms (default: the store platforms,
#                       `sub2api-plugin platforms`: linux/amd64,linux/arm64).
#   CODEX_CLI_BINS_DIR  multi-arch directory (<os>_<arch>/sub2api-codex-cli) to
#                       stage into the codex plugin's runtimes/<os>-<arch>/.
#   CODEX_CLI_BIN       single-arch sub2api-codex-cli binary to stage into the
#                       codex plugin's runtimes/${TARGETOS}-${TARGETARCH}/.
#   GROK_CLI_BINS_DIR   multi-arch directory (<os>_<arch>/sub2api-grok-cli) to
#                       stage into the grok-build plugin's runtimes/<os>-<arch>/.
#   GROK_CLI_BIN        single-arch sub2api-grok-cli binary to stage into the
#                       grok-build plugin's runtimes/${TARGETOS}-${TARGETARCH}/.
#   REQUIRE_EXEC_HELPERS=1  pass --require-exec-helpers to pack: every built
#                       platform needs its exec helpers, or only those of
#                       EXEC_PLATFORMS=os/arch,... (a single-arch helper build).
#   SKIP_DB_CHECK=1     pack without comparing the GORM models with migrations/
#                       (pack --skip-db-check), where no PostgreSQL can run: the
#                       image build (root, no network). TestDBCheck covers it.
set -eu

if [ $# -lt 3 ]; then
  sed -n '2,52p' "$0"
  exit 2
fi

OUT=$1
KEYDIR=$2
KEYID=$3
PUBLISHER=${4:-sub2api}

NEXT=$(cd "$(dirname "$0")/../../.." && pwd)
mkdir -p "$OUT/test"
OUT=$(cd "$OUT" && pwd)
KEYDIR=$(cd "$KEYDIR" && pwd)
KEY="$KEYDIR/$KEYID.key"
if [ ! -f "$KEY" ]; then
  echo "missing $KEY; create it with: sub2api-plugin keygen --key-id $KEYID --out $KEYDIR" >&2
  exit 1
fi

WORK=$(mktemp -d 2>/dev/null || mktemp -d -t sub2api-plugin)
trap 'rm -rf "$WORK"' EXIT INT TERM

BIN=${SUB2API_PLUGIN:-}
if [ -z "$BIN" ]; then
  if command -v sub2api-plugin >/dev/null 2>&1; then
    BIN=$(command -v sub2api-plugin)
  else
    BIN="$WORK/sub2api-plugin"
    case "$(go env GOOS)" in windows) BIN="$BIN.exe" ;; esac
    (cd "$NEXT/tools/sub2api-plugin" && CGO_ENABLED=0 go build -o "$BIN" .)
  fi
fi

# The platforms built into every package: the store platforms unless
# PLATFORMS narrows them (build's own default is the local platform only).
if [ -z "${PLATFORMS:-}" ]; then
  PLATFORMS=$("$BIN" platforms | tr '\n' ',' | sed 's/,$//')
fi

# built_platform <os-arch>: whether PLATFORMS builds it. A helper is staged
# only for a platform whose plugin binary is built.
built_platform() {
  case ",$PLATFORMS," in
    *",$(printf '%s' "$1" | tr - /),"*) return 0 ;;
  esac
  return 1
}

# stage_single_helper <stage_dir> <bin_name> <bin_file>
stage_single_helper() {
  stage_dir=$1; bin_name=$2; bin_file=$3
  if [ ! -f "$bin_file" ]; then
    echo "missing helper binary: $bin_file" >&2
    exit 1
  fi
  helper_os=${TARGETOS:-$(go env GOOS)}
  helper_arch=${TARGETARCH:-$(go env GOARCH)}
  dest_name=$bin_name
  case "$helper_os" in
    windows)
      case "$dest_name" in *.exe) ;; *) dest_name="$dest_name.exe" ;; esac
      ;;
  esac
  if ! built_platform "$helper_os-$helper_arch"; then
    echo "warning: $bin_name for $helper_os-$helper_arch skipped: not in PLATFORMS ($PLATFORMS)" >&2
    return 0
  fi
  mkdir -p "$stage_dir/runtimes/$helper_os-$helper_arch"
  cp "$bin_file" "$stage_dir/runtimes/$helper_os-$helper_arch/$dest_name"
  chmod 0755 "$stage_dir/runtimes/$helper_os-$helper_arch/$dest_name"
}

# stage_helper <stage_dir> <bin_name> <bins_dir> <bin_file>
stage_helper() {
  stage_dir=$1; bin_name=$2; bins_dir=$3; bin_file=$4
  if [ -n "$bins_dir" ]; then
    if [ ! -d "$bins_dir" ]; then
      echo "missing helper binaries directory: $bins_dir" >&2
      exit 1
    fi
    staged=0
    for sub in "$bins_dir"/*/; do
      [ -d "$sub" ] || continue
      base=$(basename "$sub")
      case "$base" in
        linux_amd64|linux_amd64_*) plat=linux-amd64 ;;
        linux_arm64|linux_arm64_*) plat=linux-arm64 ;;
        *) plat=$(printf '%s' "$base" | tr '_' '-') ;;
      esac
      if [ -f "$sub/$bin_name" ] && ! built_platform "$plat"; then
        staged=$((staged + 1)) # found; not built here
      elif [ -f "$sub/$bin_name" ]; then
        mkdir -p "$stage_dir/runtimes/$plat"
        cp "$sub/$bin_name" "$stage_dir/runtimes/$plat/$bin_name"
        chmod 0755 "$stage_dir/runtimes/$plat/$bin_name"
        staged=$((staged + 1))
      fi
    done
    if [ "$staged" -eq 0 ] && [ -f "$bins_dir/$bin_name" ]; then
      stage_single_helper "$stage_dir" "$bin_name" "$bins_dir/$bin_name"
      staged=1
    fi
    if [ "$staged" -eq 0 ]; then
      echo "no $bin_name found under $bins_dir" >&2
      exit 1
    fi
  elif [ -n "$bin_file" ]; then
    stage_single_helper "$stage_dir" "$bin_name" "$bin_file"
  fi
}

# package <plugin> <stage name> <dest dir> [overlay] [tags]
package() {
  plugin=$1; name=$2; dest=$3; overlay=${4:-}; tags=${5:-}
  dir="$NEXT/plugins/$plugin"
  stage="$WORK/stage/$name"

  set -- build --dir "$dir" --out "$stage"
  [ -n "$overlay" ] && set -- "$@" --overlay "$overlay"
  [ -n "$tags" ] && set -- "$@" --tags "$tags"
  set -- "$@" --platforms "$PLATFORMS"
  "$BIN" "$@" >/dev/null

  case "$plugin" in
    codex)
      stage_helper "$stage" "sub2api-codex-cli" "${CODEX_CLI_BINS_DIR:-}" "${CODEX_CLI_BIN:-}"
      ;;
    grok-build)
      stage_helper "$stage" "sub2api-grok-cli" "${GROK_CLI_BINS_DIR:-}" "${GROK_CLI_BIN:-}"
      ;;
  esac

  # One package with every platform built: the built-in package and the
  # local market's (registry import lists it for both platforms).
  set -- pack --dir "$dir" --runtimes "$stage" --out-dir "$dest" --all-platforms
  if [ "${REQUIRE_EXEC_HELPERS:-0}" = "1" ]; then
    set -- "$@" --require-exec-helpers
    [ -n "${EXEC_PLATFORMS:-}" ] && set -- "$@" --exec-platforms "$EXEC_PLATFORMS"
  fi
  # An overlay fixture carries migrations ahead of the plugin's GORM models
  # on purpose (dynweight's upgrade adds a column no model maps): db check,
  # which compares the overlay's migrations too, does not apply to it.
  if [ -n "$overlay" ] || [ "${SKIP_DB_CHECK:-0}" = "1" ]; then
    set -- "$@" --skip-db-check
  fi
  [ -n "$overlay" ] && set -- "$@" --overlay "$overlay"
  pkg=$("$BIN" "$@")
  "$BIN" sign --key "$KEY" --key-id "$KEYID" --publisher "$PUBLISHER" "$pkg"
}

# The plugins that go into the market are discovered, not listed: every
# next/plugins/<name> holding a manifest.json is packaged at its manifest
# version. Adding a plugin therefore needs no edit here.
if [ -n "${PLUGINS:-}" ]; then
  names=$PLUGINS
else
  names=
  for dir in "$NEXT"/plugins/*/; do
    [ -f "$dir/manifest.json" ] || continue
    names="$names $(basename "$dir")"
  done
fi
if [ -z "$(printf '%s' "$names" | tr -d ' ')" ]; then
  echo "no plugins with a manifest.json under $NEXT/plugins" >&2
  exit 1
fi
for name in $names; do
  if [ ! -f "$NEXT/plugins/$name/manifest.json" ]; then
    echo "$NEXT/plugins/$name/manifest.json missing" >&2
    exit 1
  fi
  echo "==> packaging $name" >&2
  package "$name" "$name-base" "$OUT"
done

# Extra packages the e2e suite needs. These are overlays of a plugin already
# packaged above (a second version, a differently tagged build), not plugins of
# their own, so they stay explicit.
package anthropic anthropic-upgrade "$OUT" testdata/upgrade
package dynweight dynweight-upgrade "$OUT" testdata/upgrade
package guard guard-test "$OUT/test" testdata/guardtest guardtest

# The market's registry: each package's version file with a relative url,
# so the index works wherever the directory is served.
"$BIN" registry import --registry "$WORK/registry" --repo touwaeriol/sup2api --trust official "$OUT"/*.s2plugin >/dev/null
"$BIN" index --dev --registry "$WORK/registry" --out "$OUT/index.json"
if [ -f "$KEYDIR/$KEYID.pub" ]; then
  "$BIN" verify --pub "$KEYDIR/$KEYID.pub" "$OUT"/*.s2plugin "$OUT"/test/*.s2plugin
fi
