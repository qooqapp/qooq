package ingress

import (
	"context"
	"errors"
	"testing"

	"github.com/qooqapp/qooq/internal/core"
	"github.com/qooqapp/qooq/internal/runtime"
)

// The proxy is the qooq-ingress in the default namespace. One of the same name
// in a tenant's namespace is an ordinary app: it gets routed like any other,
// and sync never mistakes its container for the proxy (which would join it to
// every routed component's network).
func TestATenantComponentNamedLikeTheProxyIsNotTheProxy(t *testing.T) {
	m := testManager(Config{HTTPPort: 80, AdvertiseHost: func() string { return "192.168.1.50" }})

	proxy := runningComponent(ComponentName, []runtime.PortMapping{{ContainerPort: 80}}, nil)
	proxy.ID, proxy.Spec.Namespace, proxy.Status.ContainerID = "p", "default", "proxy-cid"
	lookalike := runningComponent(ComponentName, []runtime.PortMapping{{ContainerPort: 8080}}, nil)
	lookalike.ID, lookalike.Spec.Namespace, lookalike.Status.ContainerID = "l", "acme--prod", "lookalike-cid"

	if got := proxyContainer([]*core.Component{lookalike}); got != "" {
		t.Errorf("proxy container with only a tenant look-alike = %q, want none", got)
	}
	if got := proxyContainer([]*core.Component{lookalike, proxy}); got != "proxy-cid" {
		t.Errorf("proxy container = %q, want proxy-cid", got)
	}
	if _, ok := m.routeFor(proxy); ok {
		t.Error("the proxy got a route to itself")
	}
	if _, ok := m.routeFor(lookalike); !ok {
		t.Error("a tenant component named like the proxy was skipped as if it were the proxy")
	}
}

// Creating that look-alike is refused in the first place: the name is
// reserved outside the default namespace.
func TestTheProxyNameIsReservedOutsideTheDefaultNamespace(t *testing.T) {
	svc := newProcessService(t)
	_, err := svc.Deploy(context.Background(), core.ComponentSpec{
		Namespace: "acme--prod", Name: ComponentName, Image: "/bin/sleep", Command: []string{"60"},
	})
	if !errors.Is(err, core.ErrInvalidName) {
		t.Fatalf("deploy %s in a tenant namespace: err=%v, want ErrInvalidName", ComponentName, err)
	}
	_, _, err = svc.Upsert(context.Background(), core.ComponentSpec{
		Namespace: "acme--prod", Name: ComponentName, Image: "/bin/sleep", Command: []string{"60"},
	})
	if !errors.Is(err, core.ErrInvalidName) {
		t.Fatalf("upsert %s in a tenant namespace: err=%v, want ErrInvalidName", ComponentName, err)
	}
	// The default namespace still takes it: that is the proxy itself.
	deploySleeper(t, svc, ComponentName)
}
