#!/usr/bin/env bash
# What happens when things break in the middle of a deploy?
#
#   scripts/failure-test.sh
#
# Three situations a laptop really runs into, each checked for what the
# person deploying would see afterwards:
#
#   1. qooq-watcher is killed (kill -9) while a build runs
#   2. qooqd is killed (kill -9) while a build runs
#   3. the disk is too full to build (simulated with -build-min-free-disk)
#
# In each, the project must not be left stuck — the next deploy has to go
# through — and nothing the failed build started may be left running.
#
# Runs its own daemons on 17977/17978 with -instance failuretest and a
# temporary data directory; a qooq on 7777/7778 is not touched. Needs docker
# and the qooq CLI (QOOQ, PATH, or ../qooq-cli/bin/qooq).

set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
ADDR=http://127.0.0.1:17977
WADDR=http://127.0.0.1:17978
NAME=failuretest
FAILED=0
WORK=""
QOOQD_ARGS=()

step()  { printf '\n\033[1m%s\033[0m\n' "$*"; }
ok()    { printf '  \033[32mOK\033[0m    %s\n' "$*"; }
bad()   { printf '  \033[31mFAIL\033[0m  %s\n' "$*"; FAILED=1; }
info()  { printf '        %s\n' "$*"; }

pid_on() { lsof -i :"$1" -sTCP:LISTEN -t 2>/dev/null; }
wait_gone() { for _ in $(seq 1 30); do [ -z "$(pid_on "$1")" ] && return 0; sleep 1; done; return 1; }

start_qooqd() {
  "$REPO/bin/qooqd" -listen 127.0.0.1:17977 -data "$WORK/data/qooq.db" -instance failuretest "${QOOQD_ARGS[@]}" \
    >>"$WORK/qooqd.log" 2>&1 &
  for _ in $(seq 1 60); do curl -sf "$ADDR/v1/healthz" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}
start_watcher() {
  (cd "$WORK/data" && QOOQ_WATCHER_HTTP_PORT=17978 QOOQ_WATCHER_QOOQD_ADDR=$ADDR \
    QOOQ_WATCHER_SQLITE_PATH="$WORK/data/watcher.db" QOOQ_WATCHER_MOUNTS_DIR="$WORK/data/mounts" \
    QOOQ_WATCHER_ARTIFACTS_DIR="$WORK/data/artifacts" QOOQ_WATCHER_UPLOADS_DIR="$WORK/data/uploads" \
    "$REPO/bin/qooq-watcher" >>"$WORK/watcher.log" 2>&1 &)
  for _ in $(seq 1 60); do curl -sf "$WADDR/healthz" >/dev/null 2>&1 && return 0; sleep 1; done
  return 1
}
kill9() { local p; p=$(pid_on "$1"); [ -n "$p" ] && kill -9 $p; wait_gone "$1"; }

cleanup() {
  step "clean up"
  if [ -n "$(pid_on 17978)" ]; then
    "$QOOQ" watch rm "$NAME" >/dev/null 2>&1 && info "removed $NAME"
  fi
  for p in 17977 17978; do q=$(pid_on $p); [ -n "$q" ] && kill $q; done
  wait_gone 17977; wait_gone 17978
  docker ps -aq --filter label=qooq.instance=failuretest | xargs -r docker rm -f >/dev/null 2>&1
  [ -n "$WORK" ] && rm -rf "$WORK"
}
trap cleanup EXIT

# field KEY: the value of KEY in `qooq watch get` (the whole rest of the line).
field() { "$QOOQ" watch get "$NAME" 2>/dev/null | awk -v k="$1:" '$1==k {sub(/^[^:]*:[ \t]*/, ""); print; exit}'; }

# wait_status WANT SECONDS: until last_build_status is WANT.
wait_status() {
  local i
  for i in $(seq 1 "$2"); do [ "$(field last_build_status)" = "$1" ] && return 0; sleep 1; done
  return 1
}

# A build step that takes a while, so there is a build to interrupt.
make_project() {
  mkdir -p "$WORK/src"
  cp -R "$REPO/examples/static-web/." "$WORK/src/"
  sed -i.bak -E "s/^app:.*/app: $NAME/" "$WORK/src/qooq.yaml" && rm -f "$WORK/src/qooq.yaml.bak"
  printf 'FROM nginx:alpine\nRUN sleep 25\nCOPY index.html /usr/share/nginx/html/index.html\n' >"$WORK/src/Dockerfile"
}

# answers: the app serves the page.
answers() {
  local url code
  url=$("$QOOQ" component get "$NAME" 2>/dev/null | awk '/^endpoints:/{print $2}' | tr -d ',')
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$url/")
  [ "$code" = 200 ]
}

# no_stray_build_containers: an interrupted build must not leave its step
# container behind (docker build's intermediate containers run "sleep 25").
no_stray_build_containers() {
  ! docker ps -a --no-trunc --format '{{.Command}}' | grep 'sleep 25' >/dev/null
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
WORK=$(mktemp -d "${TMPDIR:-/tmp}/qooq-test.XXXXXX"); mkdir -p "$WORK/data"
make -C "$REPO" build >/dev/null || { bad "make build failed"; exit 1; }
start_qooqd && start_watcher || { bad "daemons did not start"; exit 1; }
make_project
"$QOOQ" deploy "$WORK/src" >"$WORK/deploy0.out" 2>&1 && answers && ok "baseline deploy answers" \
  || { bad "baseline deploy failed: $(tail -2 "$WORK/deploy0.out")"; exit 1; }

# change_and_deploy_async N: a new revision, deployed in the background.
change_and_deploy_async() {
  echo "<!-- change $1 -->" >>"$WORK/src/index.html"
  "$QOOQ" deploy "$WORK/src" >"$WORK/deploy$1.out" 2>&1 &
}

step "1. qooq-watcher is killed while a build runs"
change_and_deploy_async 1
wait_status building 60 && info "build running" || bad "build never started"
sleep 5
kill9 17978 && info "watcher killed"
start_watcher && info "watcher restarted" || { bad "watcher did not restart"; exit 1; }
if wait_status success 180; then ok "the project builds again on its own after the restart"; else
  bad "after the restart the project is stuck at '$(field last_build_status)'"
  info "last_build_error: $(field last_build_error)"
fi
answers && ok "the app still answers" || bad "the app does not answer"
sleep 3; no_stray_build_containers && ok "no build container left behind" || bad "an interrupted build container is still there"

step "2. qooqd is killed while a build runs"
change_and_deploy_async 2
wait_status building 60 && info "build running" || bad "build never started"
sleep 5
kill9 17977 && info "qooqd killed"
start_qooqd && info "qooqd restarted" || { bad "qooqd did not restart"; exit 1; }
if wait_status success 240; then ok "the project builds again after qooqd is back"; else
  bad "after qooqd came back the project is at '$(field last_build_status)'"
  info "last_build_error: $(field last_build_error)"
fi
answers && ok "the app answers" || bad "the app does not answer"
fails=$(field failures_in_row)
case "${fails:-0}" in 0|0*) ok "the daemon going away was not counted against the project" ;;
  *) bad "failures_in_row is $fails: a daemon restart counted as the project failing" ;; esac
sleep 3; no_stray_build_containers && ok "no build container left behind" || bad "an interrupted build container is still there"

step "3. not enough free disk"
kill -TERM "$(pid_on 17977)"; wait_gone 17977
QOOQD_ARGS=(-build-min-free-disk 99% -build-disk-path "$WORK")
start_qooqd || { bad "qooqd did not start with the disk limit"; exit 1; }
echo "<!-- change 3 -->" >>"$WORK/src/index.html"
"$QOOQ" deploy "$WORK/src" >"$WORK/deploy3.out" 2>&1
wait_status failed 60 || true
err=$(field last_build_error)
case "$err" in *[Dd]isk*|*space*) ok "the failure says it is the disk: ${err:0:90}" ;;
  *) bad "the failure does not mention the disk: ${err:-<none>}" ;; esac
answers && ok "the running version keeps answering" || bad "the running version stopped answering"
fails=$(field failures_in_row)
case "${fails:-0}" in 0|0*) ok "a full disk was not counted against the project" ;;
  *) bad "failures_in_row is $fails: a full disk counted as the project failing" ;; esac
kill -TERM "$(pid_on 17977)"; wait_gone 17977
QOOQD_ARGS=()
start_qooqd || { bad "qooqd did not restart"; exit 1; }
"$QOOQ" deploy "$WORK/src" --force >"$WORK/deploy4.out" 2>&1
wait_status success 120 && ok "with space back, the next deploy goes through" || bad "with space back the project is at '$(field last_build_status)'"

step "result"
if [ "$FAILED" = 0 ]; then
  printf '  \033[32mall passed\033[0m\n'
else
  printf '  \033[31msomething failed\033[0m\n'
  for f in "$WORK"/*.log; do echo "--- $(basename "$f") (last 20 lines)"; tail -20 "$f"; done
  exit 1
fi
