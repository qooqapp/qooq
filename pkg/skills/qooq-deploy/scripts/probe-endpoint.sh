# probe-endpoint.sh -- sourced by wait-and-verify.sh. Not run on its own.
#
# probe_endpoint <base URL> <path> sets CODE, BODY and REDIRECT_AWAY.
#
# Redirects are followed while they stay on the app's own host name (a / that
# sends the browser to /login is a page that works, and so is an http address
# that the ingress sends on to https); the status checked is the final one. A
# redirect to another host is not followed -- the script would be requesting
# whatever URL the app names -- and REDIRECT_AWAY says where it pointed.

# host_of prints a URL's host name, without scheme, userinfo or port.
host_of() {
  printf '%s' "$1" | sed -E 's#^[A-Za-z][A-Za-z0-9+.-]*://##; s#[/?\#].*##; s#^.*@##; s#^(\[[^]]*\]).*#\1#; s#^([^[][^:]*):.*#\1#' | tr 'A-Z' 'a-z'
}

probe_endpoint() {
  local host url out next _hop
  host=$(host_of "$1")
  url="$1$2"
  REDIRECT_AWAY=""
  for _hop in 1 2 3 4 5 6; do
    # Body, then the redirect target and the status on the last two lines.
    # Status last: $(...) strips trailing newlines, which would eat an
    # empty redirect target written after it.
    out=$(curl -s -m 8 -w '\n%{redirect_url}\n%{http_code}' "$url" 2>/dev/null)
    CODE="${out##*$'\n'}"; out="${out%$'\n'*}"
    next="${out##*$'\n'}"
    BODY="${out%$'\n'*}"
    [ "$out" = "$next" ] && BODY=""
    case "$CODE" in [0-9][0-9][0-9]) ;; *) CODE=000 ;; esac
    case "$CODE" in 3??) ;; *) return 0 ;; esac
    [ -n "$next" ] || return 0
    if [ "$(host_of "$next")" != "$host" ]; then
      REDIRECT_AWAY="$next"
      return 0
    fi
    url="$next"
  done
}
