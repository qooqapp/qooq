package monitor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/qooqapp/qooq/internal/core"
)

// An app that redirects its health path (to https, to a login page on the
// public domain) is answering. The probe counts a 3xx as healthy; following
// the redirect judged the app by a target unreachable from here instead.
func TestHTTPProbeCountsARedirectAsHealthy(t *testing.T) {
	var followed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		followed.Store(true)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	_, portStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ := strconv.Atoi(portStr)

	m := New(&fakeRuntime{}, mustService(t), discardLogger())
	p := &healthProber{
		m:      m,
		hc:     &core.HealthCheck{Type: core.HealthCheckHTTP, HTTPPath: "/healthz", TimeoutSeconds: 5},
		target: httpProbeTarget{hostPort: port},
	}
	if !p.probe(context.Background()) {
		t.Error("a 302 from the health path counted as a failure")
	}
	if followed.Load() {
		t.Error("the probe followed the redirect")
	}
}
