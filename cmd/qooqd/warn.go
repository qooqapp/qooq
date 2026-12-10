package main

import (
	"fmt"
	"net"
	"strings"
)

// checkAuthExposure refuses to start qooqd when its API would be reachable
// by someone other than this machine's own user with no bearer token.
//
// The API builds and runs arbitrary images and bind-mounts arbitrary host
// paths, so whoever can call it has root on the host. With no token, the only
// thing in front of it is a Host-header guard, and that guard only stops
// browsers: any other client sets whatever Host header it likes. So binding
// past loopback without a token is open to the whole network, and widening
// the guard with -allowed-hosts is an explicit request for exactly that.
// Both used to start with a warning; neither is a configuration anyone should
// be running, so both are now refused at startup with the way out.
func checkAuthExposure(listenAddr, token string, extraHosts []string) error {
	if token != "" {
		return nil
	}
	const fix = "set a token with -token or QOOQ_TOKEN (for example QOOQ_TOKEN=$(openssl rand -hex 32)) and give the same token to clients"
	if !isLoopbackListen(listenAddr) {
		return fmt.Errorf("refusing to start: -listen %s is reachable from other machines and no token is set; "+
			"anyone who can reach it could run containers with full access to this host. "+
			"To fix it, %s, or listen on 127.0.0.1", listenAddr, fix)
	}
	if len(extraHosts) > 0 {
		return fmt.Errorf("refusing to start: -allowed-hosts (%s) is set but no token is; "+
			"the Host-header check only stops browsers, so those names would reach an API that can run containers "+
			"with full access to this host, unauthenticated. To fix it, %s", strings.Join(extraHosts, ","), fix)
	}
	return nil
}

// isLoopbackListen reports whether a listen address can only be reached from
// this machine. A missing or empty host (":7777") means every interface, which
// is the case this exists to catch.
func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		// Unparseable: let the listener report the real problem rather than
		// guessing about reachability here.
		return true
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	// A hostname that is not "localhost" is resolved by the listener, not here;
	// treat it as reachable so the check errs toward refusing.
	return false
}
