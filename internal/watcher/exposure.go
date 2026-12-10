package watcher

import (
	"fmt"
	"net"
	"strings"
)

// checkAuthExposure refuses to start the watcher when its API would be
// reachable by anyone but this machine's own user with no http.token.
//
// The watcher API registers repositories that qooqd then builds and runs, and
// stores their credentials, so it is as powerful as qooqd's own. Without a
// token the only guard is a Host-header check, which stops browsers and no
// other client. Mirrors qooqd's rule (cmd/qooqd/warn.go): binding past
// loopback, or widening the Host check with http.allowed_hosts, needs a token.
func checkAuthExposure(host, token string, extraHosts []string) error {
	if token != "" {
		return nil
	}
	const fix = "set http.token (QOOQ_WATCHER_HTTP_TOKEN, for example $(openssl rand -hex 32)) and give clients the same value as QOOQ_WATCHER_TOKEN"
	if !isLoopbackHost(host) {
		return fmt.Errorf("refusing to start: http.host %q is reachable from other machines and no http.token is set; "+
			"anyone who can reach it could deploy repositories to this host. To fix it, %s, or bind 127.0.0.1", host, fix)
	}
	if len(extraHosts) > 0 {
		return fmt.Errorf("refusing to start: http.allowed_hosts (%s) is set but no http.token is; "+
			"the Host-header check only stops browsers, so those names would reach the API unauthenticated. To fix it, %s",
			strings.Join(extraHosts, ","), fix)
	}
	return nil
}

// isLoopbackHost reports whether a bind host can only be reached from this
// machine. Empty means every interface.
func isLoopbackHost(host string) bool {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}
