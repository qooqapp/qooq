#!/usr/bin/env bash
# Does a new qooq start cleanly on what an older one left behind?
#
#   scripts/upgrade-test.sh [FROM_TAG]     (default: the latest v* tag)
#
# Builds the daemons at FROM_TAG, deploys a project with a postgres service
# with them, writes a row into its database, stops them, then starts this
# checkout's daemons on the same data and checks what a user upgrading would
# notice: the project is still listed and successful, its app and database
# were adopted rather than recreated, the row is still there, the app still
# answers, and a redeploy works.
#
# Runs its own pair of daemons on 17977/17978 with their own -instance and a
# temporary data directory, so it does not touch a qooq already running on
# 7777/7778. Needs docker, git and the qooq CLI (QOOQ, PATH, or
# ../qooq-cli/bin/qooq).

set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
FROM="${1:-$(git -C "$REPO" describe --tags --abbrev=0 --match 'v*' 2>/dev/null)}"
ADDR=http://127.0.0.1:17977
WADDR=http://127.0.0.1:17978
NAME=upgradetest
FAILED=0
WORK=""
PIDS=""

step()  { printf '\n\033[1m%s\033[0m\n' "$*"; }
ok()    { printf '  \033[32mOK\033[0m    %s\n' "$*"; }
bad()   { printf '  \033[31mFAIL\033[0m  %s\n' "$*"; FAILED=1; }
info()  { printf '        %s\n' "$*"; }

stop_daemons() {
  for p in 17977 17978; do
    pid=$(lsof -i :$p -sTCP:LISTEN -t 2>/dev/null)
    [ -n "$pid" ] && kill $pid 2>/dev/null
  done
  for _ in $(seq 1 30); do
    lsof -i :17977 -i :17978 -sTCP:LISTEN -t >/dev/null 2>&1 || return 0
    sleep 1
  done
  echo "daemons on 17977/17978 did not stop" >&2
  return 1
}

cleanup() {
  step "clean up"
  if lsof -i :17978 -sTCP:LISTEN -t >/dev/null 2>&1; then
    "$QOOQ" watch rm "$NAME" --watcher-addr "$WADDR" >/dev/null 2>&1 && info "removed $NAME"
  fi
  stop_daemons
  if [ -n "$WORK" ]; then
    git -C "$REPO" worktree remove --force "$WORK/old" >/dev/null 2>&1
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

step "environment"
[ -n "$FROM" ] || { bad "no v* tag to upgrade from"; exit 1; }
QOOQ="${QOOQ:-}"
if [ -z "$QOOQ" ]; then
  for cand in "$REPO/../qooq-cli/bin/qooq" "$(command -v qooq 2>/dev/null)"; do
    [ -n "$cand" ] && [ -x "$cand" ] && QOOQ="$cand" && break
  done
fi
[ -n "$QOOQ" ] || { bad "qooq CLI not found (set QOOQ)"; exit 1; }
docker info >/dev/null 2>&1 || { bad "docker is not running"; exit 1; }
if lsof -i :17977 -i :17978 -sTCP:LISTEN -t >/dev/null 2>&1; then
  bad "something already listens on 17977/17978"; exit 1
fi
export QOOQ_ADDR=$ADDR QOOQ_WATCHER_ADDR=$WADDR
WORK=$(mktemp -d "${TMPDIR:-/tmp}/qooq-test.XXXXXX")
DATA="$WORK/data"
mkdir -p "$DATA"
ok "from $FROM to $(git -C "$REPO" describe --tags --always --dirty), CLI $QOOQ"

# start_daemons BIN_DIR LOG_SUFFIX
start_daemons() {
  "$1/qooqd" -listen 127.0.0.1:17977 -data "$DATA/qooq.db" -instance upgradetest \
    >"$WORK/qooqd-$2.log" 2>&1 &
  (cd "$DATA" && QOOQ_WATCHER_HTTP_PORT=17978 QOOQ_WATCHER_QOOQD_ADDR=$ADDR \
    QOOQ_WATCHER_SQLITE_PATH="$DATA/watcher.db" QOOQ_WATCHER_MOUNTS_DIR="$DATA/mounts" \
    QOOQ_WATCHER_ARTIFACTS_DIR="$DATA/artifacts" QOOQ_WATCHER_UPLOADS_DIR="$DATA/uploads" \
    "$1/qooq-watcher" >"$WORK/watcher-$2.log" 2>&1 &)
  for _ in $(seq 1 60); do
    curl -sf "$ADDR/v1/healthz" >/dev/null 2>&1 && curl -sf "$WADDR/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  return 1
}

container_of() { "$QOOQ" component get "$1" 2>/dev/null | awk '/^container:/{print $2}'; }
psql_in() { docker exec "$1" sh -c "psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tAc \"$2\""; }

step "1. the old version ($FROM) deploys a project with a database"
git -C "$REPO" worktree add --detach "$WORK/old" "$FROM" >/dev/null 2>&1 || { bad "cannot check out $FROM"; exit 1; }
(cd "$WORK/old" && go build -o "$WORK/old-bin/qooqd" ./cmd/qooqd && go build -o "$WORK/old-bin/qooq-watcher" ./cmd/qooq-watcher) \
  || { bad "cannot build $FROM"; exit 1; }
start_daemons "$WORK/old-bin" old || { bad "$FROM daemons did not start (logs: $WORK)"; exit 1; }
ok "$FROM daemons up"

cp -R "$REPO/examples/app-with-postgres" "$WORK/src"
sed -i.bak -E "s/^app:.*/app: $NAME/" "$WORK/src/qooq.yaml" && rm -f "$WORK/src/qooq.yaml.bak"
if "$QOOQ" deploy "$WORK/src" >"$WORK/deploy-old.out" 2>&1; then
  ok "deployed with $FROM"
else
  bad "deploy with $FROM failed: $(tail -3 "$WORK/deploy-old.out")"; exit 1
fi
APP_BEFORE=$(container_of "$NAME")
DB_BEFORE=$(container_of "$NAME-db")
[ -n "$DB_BEFORE" ] || { bad "no database container"; exit 1; }
psql_in "$DB_BEFORE" "create table upgrade_check(v text); insert into upgrade_check values ('written by $FROM')" >/dev/null \
  && ok "wrote a row into the database" || bad "could not write to the database"

step "2. stop the old daemons (apps keep running) and start this checkout's"
stop_daemons || { bad "old daemons did not stop"; exit 1; }
make -C "$REPO" build >/dev/null || { bad "make build failed"; exit 1; }
start_daemons "$REPO/bin" new || { bad "new daemons did not start on $FROM's data (logs: $WORK)"; exit 1; }
ok "started on $FROM's data"
for f in "$WORK/qooqd-new.log" "$WORK/watcher-new.log"; do
  if grep -E 'level=ERROR|ERROR|panic:' "$f" >/dev/null; then
    bad "errors in $(basename "$f"):"; grep -E 'level=ERROR|ERROR|panic:' "$f" | head -5 | sed 's/^/          /'
  fi
done

step "3. what a user would notice"
sleep 5
status=$("$QOOQ" watch ls 2>/dev/null | awk -v n="$NAME" '$1==n {for (i=1;i<=NF;i++) if ($i ~ /^(success|failed|building|needs_input|queued)/) {print $i; exit}}')
[ "$status" = success ] && ok "project listed as success" || bad "project status after upgrade: ${status:-missing}"
APP_AFTER=$(container_of "$NAME"); DB_AFTER=$(container_of "$NAME-db")
[ "$APP_AFTER" = "$APP_BEFORE" ] && ok "app container adopted, not recreated" || bad "app container changed: $APP_BEFORE -> $APP_AFTER"
[ "$DB_AFTER" = "$DB_BEFORE" ] && ok "database container adopted, not recreated" || bad "database container changed: $DB_BEFORE -> $DB_AFTER"
row=$(psql_in "$DB_AFTER" "select v from upgrade_check" 2>/dev/null)
[ "$row" = "written by $FROM" ] && ok "the row is still there" || bad "row after upgrade: ${row:-missing}"
url=$("$QOOQ" component get "$NAME" 2>/dev/null | awk '/^endpoints:/{print $2}' | tr -d ',')
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$url/healthz")
[ "$code" = 200 ] && ok "app answers at $url" || bad "app at $url answered $code"

step "4. a redeploy after the upgrade"
echo "// touched by the upgrade test" >>"$WORK/src/main.go"
if "$QOOQ" deploy "$WORK/src" >"$WORK/deploy-new.out" 2>&1; then
  ok "redeployed with the new version"
else
  bad "redeploy failed: $(tail -3 "$WORK/deploy-new.out")"
fi
DB_FINAL=$(container_of "$NAME-db")
row=$(psql_in "$DB_FINAL" "select v from upgrade_check" 2>/dev/null)
[ "$row" = "written by $FROM" ] && ok "the row survived the redeploy" || bad "row after redeploy: ${row:-missing}"

step "result"
if [ "$FAILED" = 0 ]; then
  printf '  \033[32mall passed\033[0m — %s upgrades cleanly to this checkout\n' "$FROM"
else
  printf '  \033[31msomething failed\033[0m (logs were in %s)\n' "$WORK"
  for f in "$WORK"/*.log; do echo "--- $(basename "$f")"; tail -15 "$f"; done
  exit 1
fi
