#!/bin/sh
# next-check-hub-docker.sh [<hub dir>...]
#
# The gate of next/'s CI for the images of the standalone Hub services. For
# every given directory, or when none is given for every next/hubs/<name> with
# a Dockerfile (discovered, so a new Hub needs no change here or in the
# workflow), it
#
#   1. builds the exported binary (--target <name>-hub-bin) and the runtime
#      image from the same Dockerfile, and checks they carry the same binary;
#   2. checks the image is labelled with the commit and runs as uid 10001
#      (antigravity: and that this user can run the bundled agy CLI);
#   3. starts the image on a real PostgreSQL and Redis and waits for /healthz
#      to answer 200 with every dependency healthy (antigravity: on the acp
#      channel) and the commit as its revision;
#   4. checks the console is the built one: / refers to a hashed asset that is
#      served too;
#   5. for a Hub with an embedded transport helper (internal/clibin), copies
#      the helper the running Hub extracted and checks its TLS is static.
#
# A failure prints the container's log. Every container, image tag and
# temporary file of the run is removed at the end; the build cache stays.
#
# Environment:
#   TEST_DATABASE_URL, TEST_REDIS_URL
#       Servers to use, reachable from this host. They must be disposable: the
#       Hubs create the schemas <name>_hub there and leave them behind. For
#       each one that is unset, a temporary container is started.
#   BUILDX_GHA_CACHE=1
#       Read BuildKit's GitHub Actions cache, one scope per Hub. Needs a
#       docker-container builder (docker/setup-buildx-action) and the
#       ACTIONS_* runtime variables.
#   BUILDX_GHA_CACHE_SAVE=1
#       Also write it (integration branches only).
#   AGY_SHA256
#       Pins the agy CLI of the antigravity image; empty takes the current
#       official release.
#   REVISION
#       The commit to build into the images; empty takes the checked out one.
#   DOCKER
#       The docker command, e.g. DOCKER="sudo -n docker".
#
# Needs docker with buildx, curl and jq, on the host that runs the docker
# daemon (the Hubs use the host network). Run from the repository root; usable
# locally: `sh .github/next-ci/next-check-hub-docker.sh next/hubs/codex`.
set -eu

HEALTH_TIMEOUT=30 # seconds until /healthz must answer 200
HUB_UID=10001

docker() {
  # shellcheck disable=SC2086 # DOCKER may hold a command with arguments
  command ${DOCKER:-docker} "$@"
}

fail() {
  echo "::error::$*" >&2
  exit 1
}

if [ "$#" -eq 0 ]; then
  for file in next/hubs/*/Dockerfile; do
    [ -f "$file" ] || continue
    set -- "$@" "${file%/Dockerfile}"
  done
fi
[ "$#" -gt 0 ] || fail "no Hub Dockerfiles found under next/hubs"
for tool in curl jq; do
  command -v "$tool" >/dev/null 2>&1 || fail "$tool is required"
done

revision=${REVISION:-$(git rev-parse HEAD)}
tmp=$(mktemp -d)
run_id="next-hub-smoke-$(basename "$tmp" | tr '[:upper:]' '[:lower:]' | tr -cd '[:alnum:]')"
hub_container='' # the running Hub, whose log a failure prints

cleanup() {
  rc=$?
  trap - EXIT
  set +e
  if [ "$rc" -ne 0 ] && [ -n "$hub_container" ]; then
    echo "--- docker logs $hub_container" >&2
    docker logs "$hub_container" >&2
  fi
  # Everything of this run carries its label, also what a signal interrupted.
  for id in $(docker ps -aq --filter "label=$run_id"); do
    docker rm -fv "$id" >/dev/null
  done
  for ref in $(docker image ls --format '{{.Repository}}:{{.Tag}}' --filter "reference=$run_id-*"); do
    docker image rm -f "$ref" >/dev/null
  done
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# build <name> <buildx argument>...
build() {
  build_name=$1
  shift
  if [ "${BUILDX_GHA_CACHE:-}" = 1 ]; then
    set -- --cache-from "type=gha,scope=next-hub-$build_name" "$@"
  fi
  if [ "$build_name" = antigravity ] && [ -n "${AGY_SHA256:-}" ]; then
    set -- --build-arg "AGY_SHA256=$AGY_SHA256" "$@"
  fi
  docker buildx build --progress plain --build-arg "REVISION=$revision" -f "next/hubs/$build_name/Dockerfile" "$@" next
}

# build_image <name> <tag>: the runtime image. Its build runs every stage, so
# it alone writes the cache.
build_image() {
  if [ "${BUILDX_GHA_CACHE:-}" = 1 ] && [ "${BUILDX_GHA_CACHE_SAVE:-}" = 1 ]; then
    build "$1" --load -t "$2" --cache-to "type=gha,scope=next-hub-$1,mode=max,ignore-error=true"
  else
    build "$1" --load -t "$2"
  fi
}

# in_image <image> <command> [<argument>...]: runs it as the image's own user.
in_image() {
  in_image_ref=$1
  in_image_cmd=$2
  shift 2
  docker run --rm --label "$run_id" --entrypoint "$in_image_cmd" "$in_image_ref" "$@"
}

# wait_for <what> <command>...: retries it for 60 seconds.
wait_for() {
  what=$1
  shift
  tries=0
  until "$@" >/dev/null 2>&1; do
    tries=$((tries + 1))
    [ "$tries" -lt 60 ] || fail "$what did not become ready"
    sleep 1
  done
}

# published_port <container> <port>: the host port docker picked for it.
published_port() {
  docker port "$1" "$2/tcp" | sed -n 's/^127\.0\.0\.1://p'
}

start_postgres() {
  echo "--- starting a temporary postgres:16"
  docker run -d --name "$run_id-pg" --label "$run_id" -p 127.0.0.1::5432 \
    --tmpfs /var/lib/postgresql/data -e POSTGRES_PASSWORD=sub2api postgres:16 >/dev/null
  # Over TCP: the image's init phase listens on the Unix socket only.
  wait_for "the temporary PostgreSQL" docker exec "$run_id-pg" pg_isready -h 127.0.0.1 -U postgres
  database_url="postgres://postgres:sub2api@127.0.0.1:$(published_port "$run_id-pg" 5432)/postgres?sslmode=disable"
}

start_redis() {
  echo "--- starting a temporary redis:7"
  docker run -d --name "$run_id-redis" --label "$run_id" -p 127.0.0.1::6379 redis:7 >/dev/null
  wait_for "the temporary Redis" docker exec "$run_id-redis" redis-cli ping
  redis_url="redis://127.0.0.1:$(published_port "$run_id-redis" 6379)/0"
}

# free_port prints a port nothing on this host accepts connections on. It is
# below the ephemeral range, so no outgoing connection takes it meanwhile.
free_port() {
  tries=0
  while [ "$tries" -lt 20 ]; do
    tries=$((tries + 1))
    port=$((20000 + $(od -An -N2 -tu2 /dev/urandom) % 10000))
    rc=0
    curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/" || rc=$?
    if [ "$rc" -eq 7 ]; then # connection refused
      echo "$port"
      return 0
    fi
  done
  fail "no free port found"
}

# get <url> <body file>: prints "<status> <content type>".
get() {
  curl -sS --max-time 10 -o "$2" -w '%{http_code} %{content_type}' "$1"
}

check_binary() {
  name=$1
  bin="$tmp/$name/$name-hub"
  # Made first: the docker client may run as root (DOCKER="sudo ...").
  mkdir "$tmp/$name"
  echo "--- $name: --target $name-hub-bin"
  build "$name" --target "$name-hub-bin" --output "type=local,dest=$tmp/$name"
  [ -s "$bin" ] || fail "$name: --target $name-hub-bin exported no $name-hub"
  [ -x "$bin" ] || fail "$name: the exported $name-hub is not executable"
}

check_image() {
  name=$1
  image=$2
  echo "--- $name: runtime image"
  build_image "$name" "$image"
  exported=$(sha256sum "$tmp/$name/$name-hub" | cut -d' ' -f1)
  shipped=$(in_image "$image" sha256sum "/app/$name-hub" | cut -d' ' -f1)
  [ "$exported" = "$shipped" ] || fail "$name: the image's /app/$name-hub is not the exported binary"
  label=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")
  [ "$label" = "$revision" ] || fail "$name: the image is labelled with revision '$label', not '$revision'"
  uid=$(in_image "$image" id -u)
  [ "$uid" = "$HUB_UID" ] || fail "$name: the image runs as uid $uid, not $HUB_UID"
  echo "$name: uid $uid, /app/$name-hub sha256 $shipped"
  if [ "$name" = antigravity ]; then
    version=$(in_image "$image" /usr/local/bin/agy --version) || fail "$name: agy --version failed as uid $uid"
    [ -n "$version" ] || fail "$name: agy --version printed nothing"
    echo "$name: agy $version"
  fi
}

start_hub() {
  name=$1
  image=$2
  port=$(free_port)
  base_url="http://127.0.0.1:$port"
  prefix="$(printf '%s' "$name" | tr '[:lower:]-' '[:upper:]_')_HUB"
  schema="$(printf '%s' "$name" | tr - _)_hub"
  echo "--- $name: starting on $base_url (schema $schema)"
  hub_container="$run_id-$name"
  docker run -d --name "$hub_container" --label "$run_id" --network host \
    -e DATABASE_URL="$database_url" \
    -e REDIS_URL="$redis_url" \
    -e "${prefix}_LISTEN=127.0.0.1:$port" \
    -e "${prefix}_SCHEMA=$schema" \
    -e "${prefix}_MASTER_KEY=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" \
    -e "${prefix}_ADMIN_PASSWORD=Hub-Docker-Smoke-123!" \
    "$image" >/dev/null
}

check_health() {
  name=$1
  body="$tmp/$name/healthz.json"
  deadline=$(($(date +%s) + HEALTH_TIMEOUT))
  while :; do
    : >"$body"
    status=$(curl -s --max-time 5 -o "$body" -w '%{http_code}' "$base_url/healthz") || true
    [ "$status" = 200 ] && break
    [ "$(docker inspect -f '{{.State.Running}}' "$hub_container")" = true ] || fail "$name: the container exited during startup"
    [ "$(date +%s)" -lt "$deadline" ] ||
      fail "$name: /healthz did not answer 200 within ${HEALTH_TIMEOUT}s (last: $status $(cat "$body"))"
    sleep 1
  done
  echo "$name: /healthz $(cat "$body")"
  # shellcheck disable=SC2016 # $revision is a jq variable
  want='.db_healthy == true and .valkey_healthy == true and .bridge_healthy == true and .revision == $revision'
  if [ "$name" = antigravity ]; then
    want="$want and .agy_available == true and .effective_engine == \"acp\""
  fi
  jq -e --arg revision "$revision" "$want" "$body" >/dev/null || fail "$name: /healthz does not satisfy: $want"
}

check_console() {
  name=$1
  page="$tmp/$name/index.html"
  got=$(get "$base_url/" "$page") || fail "$name: GET / failed"
  case $got in
    "200 text/html"*) ;;
    *) fail "$name: GET / answered $got, not 200 text/html" ;;
  esac
  # The placeholder tracked in git has no script; the source page names /src/main.ts.
  asset=$(sed -n 's/.*<script[^>]* src="\(\/assets\/[^"]*\.js\)".*/\1/p' "$page" | head -n1)
  if [ -z "$asset" ]; then
    cat "$page" >&2
    fail "$name: GET / is not the built console (no /assets/*.js script)"
  fi
  got=$(get "$base_url$asset" "$tmp/$name/asset.js") || fail "$name: GET $asset failed"
  case $got in
    "200 "*javascript*) ;;
    *) fail "$name: GET $asset answered $got, not 200 with a JavaScript type" ;;
  esac
  [ -s "$tmp/$name/asset.js" ] || fail "$name: GET $asset is empty"
  echo "$name: console serves $asset"
}

# The helper runs from <state dir>/cli/<sha256>/ (next/subhub/clibin).
check_helper_tls() {
  name=$1
  mkdir "$tmp/$name/cli"
  docker cp "$hub_container:/app/state/cli" - | tar -xf - -C "$tmp/$name/cli" --no-same-owner
  find "$tmp/$name/cli" -type f -name "sub2api-*-cli" >"$tmp/$name/helpers"
  [ "$(wc -l <"$tmp/$name/helpers")" -eq 1 ] || {
    cat "$tmp/$name/helpers" >&2
    fail "$name: expected exactly one extracted transport helper under /app/state/cli"
  }
  sh .github/next-ci/next-check-static-tls.sh "$(cat "$tmp/$name/helpers")"
}

for hub in "$@"; do
  hub=${hub%/}
  [ -f "$hub/Dockerfile" ] || fail "$hub has no Dockerfile"
  [ "$hub" = "next/hubs/${hub##*/}" ] || fail "$hub is not a next/hubs/<name> directory (run from the repository root)"
done

database_url=${TEST_DATABASE_URL:-}
redis_url=${TEST_REDIS_URL:-}
[ -n "$database_url" ] || start_postgres
[ -n "$redis_url" ] || start_redis

for hub in "$@"; do
  hub=${hub%/}
  name=${hub##*/}
  image="$run_id-$name:smoke"
  echo "::group::$hub"
  check_binary "$name"
  check_image "$name" "$image"
  start_hub "$name" "$image"
  check_health "$name"
  check_console "$name"
  if [ -d "$hub/internal/clibin" ]; then
    check_helper_tls "$name"
  fi
  # A regular stop, so the Hub gives up its singleton lease in Redis.
  docker stop -t 30 "$hub_container" >/dev/null
  docker rm -v "$hub_container" >/dev/null
  hub_container=''
  echo "$hub: ok"
  echo "::endgroup::"
done
echo "checked $# Hub image(s)"
