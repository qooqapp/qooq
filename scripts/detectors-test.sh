#!/usr/bin/env bash
# Do custom project types work end to end, against real daemons?
#
#   scripts/detectors-test.sh
#
# The unit tests cover loading, matching and rendering. This covers what only
# shows with a real watcher and docker build:
#
#   1. a project with no Dockerfile and no qooq.yaml, matched by a custom
#      type, builds from that type's template and answers
#   2. a type added while the watcher runs is used without a restart
#   3. a broken type is named in the watcher log and does not stop the others
#   4. a detectors directory others can write to is not used at all, and a
#      project generated from one of its types says where to look
#
# Runs its own daemons on 17977/17978 with -instance detectorstest and a
# temporary data directory; a qooq on 7777/7778 is not touched. Needs docker
# and the qooq CLI (QOOQ, PATH, or ../qooq-cli/bin/qooq).

set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
ADDR=http://127.0.0.1:17977
WADDR=http://127.0.0.1:17978
FAILED=0
WORK=""
DEPLOYED=()

step()  { printf '\n\033[1m%s\033[0m\n' "$*"; }
ok()    { printf '  \033[32mOK\033[0m    %s\n' "$*"; }
bad()   { printf '  \033[31mFAIL\033[0m  %s\n' "$*"; FAILED=1; }
info()  { printf '        %s\n' "$*"; }

pid_on() { lsof -i :"$1" -sTCP:LISTEN -t 2>/dev/null; }
wait_gone() { for _ in $(seq 1 30); do [ -z "$(pid_on "$1")" ] && return 0; sleep 1; done; return 1; }

start_qooqd() {
  "$REPO/bin/qooqd" -listen 127.0.0.1:17977 -data "$WORK/data/qooq.db" -instance detectorstest \
    >>"$WORK/qooqd.log" 2>&1 &
  for _ in $(seq 1 60); do curl -sf "$ADDR/v1/healthz" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}
start_watcher() {
  (cd "$WORK/data" && QOOQ_WATCHER_HTTP_PORT=17978 QOOQ_WATCHER_QOOQD_ADDR=$ADDR \
    QOOQ_WATCHER_SQLITE_PATH="$WORK/data/watcher.db" QOOQ_WATCHER_MOUNTS_DIR="$WORK/data/mounts" \
    QOOQ_WATCHER_ARTIFACTS_DIR="$WORK/data/artifacts" QOOQ_WATCHER_UPLOADS_DIR="$WORK/data/uploads" \
    QOOQ_WATCHER_DETECTORS_DIR="$WORK/detectors" \
    "$REPO/bin/qooq-watcher" >>"$WORK/watcher.log" 2>&1 &)
  for _ in $(seq 1 60); do curl -sf "$WADDR/healthz" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}

cleanup() {
  step "clean up"
  if [ -n "$(pid_on 17978)" ]; then
    for n in "${DEPLOYED[@]}"; do "$QOOQ" watch rm "$n" >/dev/null 2>&1 && info "removed $n"; done
  fi
  for p in 17977 17978; do q=$(pid_on $p); [ -n "$q" ] && kill $q; done
  wait_gone 17977; wait_gone 17978
  docker ps -aq --filter label=qooq.instance=detectorstest | xargs -r docker rm -f >/dev/null 2>&1
  [ -n "$WORK" ] && chmod -R u+w "$WORK" 2>/dev/null && rm -rf "$WORK"
}
trap cleanup EXIT

# field NAME KEY: the value of KEY in `qooq watch get NAME`.
field() { "$QOOQ" watch get "$1" 2>/dev/null | awk -v k="$2:" '$1==k {sub(/^[^:]*:[ \t]*/, ""); print; exit}'; }

# body NAME: what the deployed app serves at /.
body() {
  local url
  url=$("$QOOQ" component get "$1" 2>/dev/null | awk '/^endpoints:/{print $2}' | tr -d ',')
  [ -n "$url" ] && curl -s --max-time 5 "$url/"
}

# generated NAME: the manifest the watcher generated for target NAME.
generated() { curl -s "$WADDR/v1/targets/$1/manifest"; }

# add_type NAME MARKER: a custom type for projects that have the file MARKER,
# serving the project's files with busybox httpd. Nothing in a repo can do
# this; the build recipe is only ever on this machine.
add_type() {
  mkdir -p "$WORK/detectors/$1"
  cat >"$WORK/detectors/$1/detector.yaml" <<EOF
match:
  all: [$2]
port: 8080
note: "a $1 project"
vars:
  base_image: "busybox:1.36"
EOF
  cat >"$WORK/detectors/$1/Dockerfile.tmpl" <<'EOF'
FROM {{.base_image}}
COPY . /www
EXPOSE {{.port}}
CMD ["httpd", "-f", "-p", "{{.port}}", "-h", "/www"]
EOF
}

# project NAME MARKER TEXT: a directory with only MARKER and an index.html.
project() {
  mkdir -p "$WORK/src/$1"
  echo "$3" >"$WORK/src/$1/index.html"
  echo "marker" >"$WORK/src/$1/$2"
}

# deploy NAME: upload the project; waits for the outcome.
deploy() {
  DEPLOYED+=("$1")
  "$QOOQ" deploy "$WORK/src/$1" --name "$1" >"$WORK/deploy-$1.out" 2>&1
}

step "environment"
QOOQ="${QOOQ:-}"
if [ -z "$QOOQ" ]; then
  for cand in "$REPO/../qooq-cli/bin/qooq" "$(command -v qooq 2>/dev/null)"; do
    [ -n "$cand" ] && [ -x "$cand" ] && QOOQ="$cand" && break
  done
fi
[ -n "$QOOQ" ] || { bad "qooq CLI not found (set QOOQ)"; exit 1; }
docker info >/dev/null 2>&1 || { bad "docker is not running"; exit 1; }
[ -z "$(pid_on 17977)$(pid_on 17978)" ] || { bad "something already listens on 17977/17978"; exit 1; }
export QOOQ_ADDR=$ADDR QOOQ_WATCHER_ADDR=$WADDR
WORK=$(mktemp -d "${TMPDIR:-/tmp}/qooq-test.XXXXXX"); mkdir -p "$WORK/data" "$WORK/src"
# Owner-only, as ~/.qooq/detectors would be. mktemp -d already is 0700.
mkdir -m 0755 "$WORK/detectors"
make -C "$REPO" build >/dev/null || { bad "make build failed"; exit 1; }
add_type hellosite hello.site
start_qooqd && start_watcher || { bad "daemons did not start"; exit 1; }

step "1. a custom type builds a project that has no Dockerfile"
project site-a hello.site "custom type A"
if deploy site-a; then ok "deploy succeeded"; else
  bad "deploy failed: $(tail -3 "$WORK/deploy-site-a.out")"
fi
generated site-a | grep 'template: hellosite' >/dev/null && ok "the generated qooq.yaml uses template: hellosite" \
  || { bad "the generated qooq.yaml does not name the custom type"; generated site-a | sed 's/^/        /'; }
[ "$(body site-a)" = "custom type A" ] && ok "the app answers with the project's page" \
  || bad "the app answered '$(body site-a)'"

step "2. a type added while the watcher runs is used without a restart"
add_type notesite notes.site
project site-b notes.site "custom type B"
if deploy site-b && [ "$(body site-b)" = "custom type B" ]; then ok "the new type deployed a project"; else
  bad "the new type was not used: $(tail -3 "$WORK/deploy-site-b.out")"
fi

step "3. a broken type does not stop the others"
mkdir -p "$WORK/detectors/broken"
printf 'match: {}\n' >"$WORK/detectors/broken/detector.yaml"
project site-c hello.site "still works"
if deploy site-c && [ "$(body site-c)" = "still works" ]; then ok "a project of a working type still deploys"; else
  bad "deploying next to a broken type failed: $(tail -3 "$WORK/deploy-site-c.out")"
fi
grep -i 'error' "$WORK/watcher.log" | grep -q 'broken' \
  && ok "the watcher log names the broken type" || bad "the watcher log does not mention the broken type"
rm -rf "$WORK/detectors/broken"

step "4. a detectors directory others can write to is not used"
chmod 0777 "$WORK/detectors"
project site-d hello.site "must not be served by the custom type"
deploy site-d
if generated site-d | grep 'template: hellosite' >/dev/null; then
  bad "a type from a world-writable directory was used"
else
  ok "the world-writable directory's types were ignored"
fi
grep -q 'can be written by other users' "$WORK/watcher.log" && ok "the watcher log says why" || bad "the watcher log does not say the directory is writable by others"
# A project generated from a type that no longer loads must point at the
# cause, not at its own manifest.
"$QOOQ" watch trigger site-a --force >/dev/null 2>&1
for _ in $(seq 1 60); do [ "$(field site-a last_build_status)" = failed ] && break; sleep 1; done
err=$(field site-a last_build_error)
case "$err" in *"qooq detector ls"*) ok "the stale project's error points at qooq detector ls" ;;
  *) bad "the stale project's error is: ${err:-<none>}" ;; esac
[ "$(body site-a)" = "custom type A" ] && ok "the running version keeps answering" || bad "the running version stopped answering"
chmod 0755 "$WORK/detectors"
"$QOOQ" watch trigger site-a --force >/dev/null 2>&1
for _ in $(seq 1 120); do [ "$(field site-a last_build_status)" = success ] && break; sleep 1; done
[ "$(field site-a last_build_status)" = success ] && ok "with the directory fixed, the project deploys again" \
  || bad "with the directory fixed the project is at '$(field site-a last_build_status)'"

step "result"
if [ "$FAILED" = 0 ]; then
  printf '  \033[32mall passed\033[0m\n'
else
  printf '  \033[31msomething failed\033[0m\n'
  for f in "$WORK"/*.log; do echo "--- $(basename "$f") (last 20 lines)"; tail -20 "$f"; done
  exit 1
fi
