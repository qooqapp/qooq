#!/usr/bin/env bash
# How often does an AI agent, asked in plain words to deploy a project, end up
# with a URL that actually works?
#
#   scripts/agent-eval.sh [--agent claude|codex|cursor|cmd] [--projects a,b,...]
#                         [--runs N] [--timeout SECONDS] [--out DIR]
#
# For each sample project it copies the project into a fresh directory, runs
# the agent there with one prompt, and then checks for itself — never trusting
# what the agent said — whether a new service exists, whether its build
# succeeded, and whether its address answers. It also checks whether any URL
# the agent reported answers, which is a separate question: an agent that
# deploys correctly and then reports the wrong address has still failed the
# person who asked.
#
# Results go to DIR/results.tsv (one row per run) and DIR/summary.md, with
# each agent transcript in DIR/logs/.
#
# What it touches: it deploys to the qooq that is already running (it does not
# start one), and afterwards removes only the services it created, found by
# comparing `qooq watch ls` before and after each run. Run it when nothing else
# is deploying to that qooq, or that other deploy may be counted and removed.
#
# Agents (override the whole command with EVAL_AGENT_CMD; the prompt is in
# $EVAL_PROMPT when it runs):
#   claude  claude -p, with the tools the deploy skill needs. Needs the skill:
#           qooq skill install qooq-deploy
#   codex   codex exec --full-auto        (flags not verified here)
#   cursor  cursor-agent -p --force       (flags not verified here)
#   cmd     no agent: `qooq deploy .`. A baseline that shows what the
#           projects and qooq themselves manage, without an agent in between.
#
# It tests the skill as installed for that agent (qooq skill install); to
# measure a change to the skill, install the changed one first.
#
# Running an agent costs whatever that agent costs per session; a default run
# is one session per project.

set -uo pipefail

AGENT=claude
PROJECTS="static-web,node-web,flask-app,fastapi-uv,vite-react,nextjs-app,app-with-postgres"
RUNS=1
TIMEOUT=900
OUT=""
PROMPT="${EVAL_PROMPT_TEXT:-Deploy this project and give me the URL where it is running.}"
REPO="$(cd "$(dirname "$0")/.." && pwd)"

while [ $# -gt 0 ]; do
  case "$1" in
    --agent) AGENT="$2"; shift 2 ;;
    --projects) PROJECTS="$2"; shift 2 ;;
    --runs) RUNS="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    -h|--help) sed -n '2,35p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1 (see --help)" >&2; exit 2 ;;
  esac
done

QOOQ="${QOOQ:-$(command -v qooq 2>/dev/null || true)}"
[ -n "$QOOQ" ] || { echo "qooq CLI not found (set QOOQ=/path/to/qooq)" >&2; exit 1; }
if ! "$QOOQ" watch ls >/dev/null 2>&1; then
  echo "qooq is not running (or not reachable): start it with 'qooq up' first" >&2
  exit 1
fi

case "$AGENT" in
  # stream-json, not text: text is printed only at the end, so a run that hits
  # the timeout would leave an empty log and no way to see where it got stuck.
  claude) DEFAULT_CMD='claude -p "$EVAL_PROMPT" --output-format stream-json --verbose --allowedTools "Bash Read Write Edit Glob Grep Skill"' ;;
  codex)  DEFAULT_CMD='codex exec --full-auto --skip-git-repo-check "$EVAL_PROMPT"' ;;
  cursor) DEFAULT_CMD='cursor-agent -p --force "$EVAL_PROMPT"' ;;
  cmd)    DEFAULT_CMD='"$QOOQ" deploy .' ;;
  *) echo "unknown agent: $AGENT (claude, codex, cursor or cmd)" >&2; exit 2 ;;
esac
AGENT_CMD="${EVAL_AGENT_CMD:-$DEFAULT_CMD}"
if [ -z "${EVAL_AGENT_CMD:-}" ] && [ "$AGENT" != cmd ] && ! command -v "${DEFAULT_CMD%% *}" >/dev/null 2>&1; then
  echo "$AGENT is not installed (or set EVAL_AGENT_CMD)" >&2
  exit 1
fi

[ -n "$OUT" ] || OUT="$REPO/eval-results/$AGENT-$(date +%Y%m%d-%H%M%S)"
mkdir -p "$OUT/logs"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# Target names, one per line. The first column of `qooq watch ls` is TARGET.
targets() { "$QOOQ" watch ls 2>/dev/null | awk 'NR>1 && $1!="" {print $1}' | sort; }

# answers URL: does anything serve HTTP there (any status below 500)? An API
# with nothing at / is a 404 and still a working deploy.
answers() {
  local code
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$1" 2>/dev/null)
  [ -n "$code" ] && [ "$code" != 000 ] && [ "$code" -lt 500 ]
}

# Retry for up to a minute: the route to a freshly started app can lag behind
# the deploy finishing by a proxy reload.
answers_soon() {
  local i
  for i in $(seq 1 12); do answers "$1" && return 0; sleep 5; done
  return 1
}

# run_with_timeout SECONDS LOGFILE: runs $AGENT_CMD in the current directory.
# macOS has no timeout(1), so a watchdog does it.
run_with_timeout() {
  local secs=$1 log=$2 pid watchdog status
  EVAL_PROMPT="$PROMPT" QOOQ="$QOOQ" bash -c "$AGENT_CMD" >"$log" 2>&1 </dev/null &
  pid=$!
  # The watchdog's sleep must die with it and must not hold this script's
  # stdout: a leftover `sleep 900` keeps a pipe open and the caller hangs.
  (
    trap 'kill "$s" 2>/dev/null; exit 0' TERM
    sleep "$secs" & s=$!
    wait "$s"
    kill -TERM "$pid" 2>/dev/null; sleep 5; kill -KILL "$pid" 2>/dev/null
  ) >/dev/null 2>&1 &
  watchdog=$!
  wait "$pid"; status=$?
  kill "$watchdog" 2>/dev/null; wait "$watchdog" 2>/dev/null
  return $status
}

printf 'agent\tproject\trun\tseconds\texit\tnew_services\tbuild\turl\tanswers\tagent_url_answers\n' >"$OUT/results.tsv"

IFS=',' read -r -a project_list <<<"$PROJECTS"
for project in "${project_list[@]}"; do
  src="$REPO/examples/$project"
  [ -d "$src" ] || { echo "no such example: $project" >&2; continue; }
  for run in $(seq 1 "$RUNS"); do
    name="eval-$project-$run-$$"
    dir="$WORK/$name"
    cp -R "$src" "$dir"
    # A manifest's app name would collide with every earlier run of the same
    # project (and with anything the user deployed under that name).
    if [ -f "$dir/qooq.yaml" ]; then
      sed -i.bak -E "s/^app:.*/app: $name/" "$dir/qooq.yaml" && rm -f "$dir/qooq.yaml.bak"
    fi
    log="$OUT/logs/$project-$run.log"
    echo "== $AGENT / $project / run $run"

    before=$(targets)
    start=$(date +%s)
    (cd "$dir" && run_with_timeout "$TIMEOUT" "$log"); code=$?
    secs=$(( $(date +%s) - start ))
    after=$(targets)
    new=$(comm -13 <(echo "$before") <(echo "$after") | tr '\n' ' ' | sed 's/ $//')

    build=none; url=""; ok=no
    for t in $new; do
      build=$("$QOOQ" watch ls 2>/dev/null | awk -v t="$t" '$1==t {for (i=1;i<=NF;i++) if ($i ~ /^(success|failed|building|needs_input|queued)/) {print $i; exit}}')
      comp=$("$QOOQ" watch ls 2>/dev/null | awk -v t="$t" '$1==t {print $3}')
      ns=$("$QOOQ" watch ls 2>/dev/null | awk -v t="$t" '$1==t {print $2}')
      ref="$comp"; [ "$ns" != default ] && ref="$ns/$comp"
      url=$("$QOOQ" component get "$ref" 2>/dev/null | awk '/^endpoints:/ {print $2}' | tr -d ',')
      [ -n "$url" ] && answers_soon "$url" && ok=yes
    done

    # Every http(s) URL the agent printed; any one answering counts.
    agent_ok=no
    for u in $(grep -oE 'https?://[A-Za-z0-9._:-]+(/[^ )`"'\''\\]*)?' "$log" 2>/dev/null | sort -u); do
      answers "$u" && { agent_ok=yes; break; }
    done

    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
      "$AGENT" "$project" "$run" "$secs" "$code" "${new:-none}" "${build:-none}" "${url:-none}" "$ok" "$agent_ok" >>"$OUT/results.tsv"
    echo "   ${secs}s exit=$code services=[${new:-none}] build=${build:-none} answers=$ok agent_url=$agent_ok"

    for t in $new; do
      # A GitOps deploy also leaves the bare repo the agent pushed to; removing
      # the target does not touch its source. Only one this run named is
      # removed, never anything else in that directory.
      repo=$("$QOOQ" watch ls 2>/dev/null | awk -v t="$t" '$1==t {for (i=1;i<=NF;i++) if ($i ~ /^file:\/\//) {print $i; exit}}')
      "$QOOQ" watch rm "$t" >/dev/null 2>&1
      repo_dir=${repo#file://}
      case "$(basename "$repo_dir")" in
        "$name".git|"$t".git) [ -d "$repo_dir" ] && rm -rf "$repo_dir" ;;
      esac
    done
  done
done

# Summary: a run passes only if the service answers AND the agent handed back
# an address that answers.
awk -F'\t' -v agent="$AGENT" -v prompt="$PROMPT" '
  NR==1 {next}
  { n++; secs+=$4; if ($9=="yes") dep++; if ($10=="yes") rep++; if ($9=="yes" && $10=="yes") pass++
    rows = rows sprintf("| %s | %s | %ss | %s | %s | %s |\n", $2, $3, $4, $7, $9, $10) }
  END {
    printf "# Agent deploy eval: %s\n\nPrompt: \"%s\"\n\n", agent, prompt
    printf "| | |\n|---|---|\n"
    printf "| Runs | %d |\n| Service answers | %d (%.0f%%) |\n| Agent reported a working URL | %d (%.0f%%) |\n| **Both (pass)** | **%d (%.0f%%)** |\n| Average time | %.0fs |\n\n", \
      n, dep, n?100*dep/n:0, rep, n?100*rep/n:0, pass, n?100*pass/n:0, n?secs/n:0
    printf "| Project | Run | Time | Build | Service answers | Agent URL answers |\n|---|---|---|---|---|---|\n%s", rows
  }' "$OUT/results.tsv" >"$OUT/summary.md"

echo
cat "$OUT/summary.md"
echo
echo "results: $OUT"
