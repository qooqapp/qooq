package core

import (
	"context"
	"reflect"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A tenant's network is created as a tenant network (the adapter gives it an
// interface name the host firewall can match), and nobody else's is: the
// operator's own components must stay out of reach of a rule written for
// account workloads.
func TestOnlyATenantsNetworkIsCreatedAsATenantNetwork(t *testing.T) {
	for _, tc := range []struct {
		namespace, network string
		tenant             bool
	}{
		{"acme--prod", "qooq-acme--prod-web", true},
		{"default", "qooq-web", false},
		{"staging", "qooq-staging-web", false},
	} {
		rt := newFakeRuntime()
		svc := newTestService(rt, newFakeStore())
		if _, err := svc.Deploy(context.Background(), ComponentSpec{Namespace: tc.namespace, Name: "web", Image: "img:v1", Network: tc.network}); err != nil {
			t.Fatalf("%s: deploy: %v", tc.namespace, err)
		}
		if got := rt.callArgs("EnsureNetwork"); !reflect.DeepEqual(got, []string{tc.network}) {
			t.Errorf("%s: networks ensured = %v, want [%s]", tc.namespace, got, tc.network)
		}
		got := rt.callArgs("EnsureTenantNetwork")
		if tc.tenant && !reflect.DeepEqual(got, []string{tc.network}) {
			t.Errorf("%s: tenant networks = %v, want [%s]", tc.namespace, got, tc.network)
		}
		if !tc.tenant && len(got) != 0 {
			t.Errorf("%s: created %v as a tenant network", tc.namespace, got)
		}
	}
}

// A tenant component that names no network gets its own anyway — on the
// engine's default bridge it would share a segment with the operator's
// containers, which no interface-keyed firewall rule can separate. Same name
// the watcher would have picked, so the two never split one app in two.
func TestATenantComponentWithoutANetworkGetsItsOwn(t *testing.T) {
	ctx := context.Background()
	const want = "qooq-acme--prod-web"

	for name, deploy := range map[string]func(*Service, ComponentSpec) (*Component, error){
		"deploy": func(s *Service, spec ComponentSpec) (*Component, error) { return s.Deploy(ctx, spec) },
		"upsert": func(s *Service, spec ComponentSpec) (*Component, error) {
			c, _, err := s.Upsert(ctx, spec)
			return c, err
		},
	} {
		rt := newFakeRuntime()
		svc := newTestService(rt, newFakeStore())
		comp, err := deploy(svc, ComponentSpec{Namespace: "acme--prod", Name: "web", Image: "img:v1"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if comp.Spec.Network != want {
			t.Errorf("%s: network = %q, want %q", name, comp.Spec.Network, want)
		}
		if got := rt.callArgs("EnsureTenantNetwork"); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("%s: tenant networks = %v, want [%s]", name, got, want)
		}
	}

	// Reserve reports the address-bearing fields as they will be deployed.
	svc := newTestService(newFakeRuntime(), newFakeStore())
	comp, _, err := svc.Reserve(ctx, ComponentSpec{Namespace: "acme--prod", Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if comp.Spec.Network != want {
		t.Errorf("reserve: network = %q, want %q", comp.Spec.Network, want)
	}
}

// Everyone else keeps the engine default, exactly as before.
func TestANonTenantComponentWithoutANetworkStaysWithout(t *testing.T) {
	for _, ns := range []string{"", "default", "staging"} {
		rt := newFakeRuntime()
		svc := newTestService(rt, newFakeStore())
		comp, err := svc.Deploy(context.Background(), ComponentSpec{Namespace: ns, Name: "web", Image: "img:v1"})
		if err != nil {
			t.Fatalf("%q: %v", ns, err)
		}
		if comp.Spec.Network != "" {
			t.Errorf("%q: network = %q, want none", ns, comp.Spec.Network)
		}
		if n := rt.callCount("EnsureNetwork"); n != 0 {
			t.Errorf("%q: ensured %d networks for a component with none", ns, n)
		}
	}
}

// The ingress still reaches a tenant component that arrived without a
// network: the proxy joins the network it was given, and the component does
// not fall back onto the shared ingress network.
func TestTheProxyReachesATenantComponentThatArrivedWithoutANetwork(t *testing.T) {
	rt := newFakeRuntime()
	svc := newTestService(rt, newFakeStore())
	svc.SetIngressNetwork("qooq-ingress")
	ctx := context.Background()
	comp, err := svc.Deploy(ctx, ComponentSpec{Namespace: "acme--prod", Name: "web", Image: "nginx",
		Ports: []runtime.PortMapping{{ContainerPort: 80}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ConnectProxy(ctx, "proxy-cid", comp); err != nil {
		t.Fatal(err)
	}
	got := rt.callArgs("ConnectNetworkAs")
	if len(got) == 0 || got[len(got)-1] != "proxy-cid@qooq-acme--prod-web" {
		t.Errorf("connects = %v, want the proxy on the component's own network", got)
	}
	for _, a := range rt.callArgs("ConnectNetwork") {
		if a == "qooq-ingress" {
			t.Error("a tenant component joined the shared ingress network")
		}
	}
}
