#!/usr/bin/env bash
# Tests for the skill's endpoint probe (pkg/skills/qooq-deploy/scripts/
# probe-endpoint.sh) and wait-and-verify.sh's argument parsing, against a
# local stand-in server. No docker, no network, a few seconds.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPTS="$ROOT/pkg/skills/qooq-deploy/scripts"
TMP="$(mktemp -d)"
trap 'kill "${SRV_PID:-}" "${AWAY_PID:-}" 2>/dev/null; wait 2>/dev/null; rm -rf "$TMP"' EXIT
fails=0
ok()   { echo "  OK    $1"; }
fail() { echo "  FAIL  $1"; fails=$((fails + 1)); }

# A second server stands for "another host": it records any request, which
# would mean the probe followed a redirect off the app's origin.
cat > "$TMP/away.py" <<'PY'
import http.server, sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        open(sys.argv[2], "a").write(self.path + "\n")
        self.send_response(200); self.end_headers(); self.wfile.write(b"away")
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(s.server_port))
s.serve_forever()
PY
cat > "$TMP/app.py" <<'PY'
import http.server, sys
away = sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        port = self.server.server_port
        routes = {
            "/same": "/ok",
            # Another host name (the "away" server listens on 127.0.0.1 too,
            # but the name differs, which is what the probe compares).
            "/away": "http://localhost:%s/stolen" % away,
            # Same host, another scheme: what an ingress sending http on to
            # https does. Followed; nothing speaks TLS here, so it ends in 000.
            "/tls": "https://127.0.0.1:%d/ok" % port,
            "/loop": "/loop",
        }
        if self.path == "/ok":
            self.send_response(200); self.end_headers(); self.wfile.write(b"hello"); return
        if self.path in routes:
            self.send_response(302); self.send_header("Location", routes[self.path]); self.end_headers(); return
        self.send_response(404); self.end_headers()
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
open(sys.argv[1], "w").write(str(s.server_port))
s.serve_forever()
PY
# Up to 30s each: a cold python3 on a CI macOS runner took longer than 5s to
# start, and every probe then met nothing listening.
wait_port() {
  for _ in $(seq 300); do [ -s "$1" ] && return 0; sleep 0.1; done
  echo "probe-test: the stand-in server did not start ($1)" >&2
  exit 1
}
python3 "$TMP/away.py" "$TMP/away.port" "$TMP/away.hits" & AWAY_PID=$!
wait_port "$TMP/away.port"
python3 "$TMP/app.py" "$TMP/app.port" "$(cat "$TMP/away.port")" & SRV_PID=$!
wait_port "$TMP/app.port"
BASE="http://127.0.0.1:$(cat "$TMP/app.port")"

echo "probe-endpoint.sh"
. "$SCRIPTS/probe-endpoint.sh"

probe_endpoint "$BASE" /ok
[ "$CODE" = 200 ] && [ "$BODY" = hello ] && [ -z "$REDIRECT_AWAY" ] && ok "200 with its body" || fail "200: CODE=$CODE BODY=$BODY"

probe_endpoint "$BASE" /same
[ "$CODE" = 200 ] && [ "$BODY" = hello ] && ok "a redirect within the app is followed" || fail "same-origin redirect: CODE=$CODE BODY=$BODY"

probe_endpoint "$BASE" /away
if [ "$CODE" = 302 ] && [ -n "$REDIRECT_AWAY" ] && [ ! -s "$TMP/away.hits" ]; then
  ok "a redirect to another host is reported, not followed"
else
  fail "cross-origin redirect: CODE=$CODE REDIRECT_AWAY=$REDIRECT_AWAY hits=$(cat "$TMP/away.hits" 2>/dev/null)"
fi

probe_endpoint "$BASE" /tls
[ "$CODE" = 000 ] && [ -z "$REDIRECT_AWAY" ] && ok "http to https on the same host is followed, not counted as answered" || fail "tls upgrade: CODE=$CODE REDIRECT_AWAY=$REDIRECT_AWAY"

for u in "https://Example.com:8443/x?y" "http://user:pw@example.com/" "http://[::1]:8080/a" "http://example.com#f"; do
  h=$(host_of "$u")
  case "$h" in example.com|"[::1]") ;; *) fail "host_of $u -> $h" ;; esac
done
ok "host_of drops scheme, userinfo, port and path"

probe_endpoint "$BASE" /loop
[ "$CODE" = 302 ] && [ -z "$REDIRECT_AWAY" ] && ok "a redirect loop ends" || fail "loop: CODE=$CODE"

probe_endpoint "$BASE" /missing
[ "$CODE" = 404 ] && ok "404 is reported" || fail "404: CODE=$CODE"

probe_endpoint "http://127.0.0.1:9" /
[ "$CODE" = 000 ] && ok "nothing listening is 000" || fail "closed port: CODE=$CODE"

echo "wait-and-verify.sh arguments"
# An option that takes a value, last with none, used to loop forever. A
# watchdog turns a hang into a failure instead of a stuck test.
for opt in --expect --path --target; do
  bash "$SCRIPTS/wait-and-verify.sh" web "$opt" >"$TMP/out" 2>&1 & pid=$!
  ( sleep 5; kill "$pid" 2>/dev/null ) & dog=$!
  wait "$pid"; rc=$?
  kill "$dog" 2>/dev/null; wait "$dog" 2>/dev/null
  if [ "$rc" = 2 ] && grep -q "needs a value" "$TMP/out"; then
    ok "$opt with no value is refused"
  else
    fail "$opt with no value: exit $rc, $(head -c 200 "$TMP/out")"
  fi
done

echo
if [ "$fails" -gt 0 ]; then
  echo "probe-test: $fails failed"
  exit 1
fi
echo "probe-test: all passed"
