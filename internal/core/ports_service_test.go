package core

import (
	"context"
	"net"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// freeHostPort asks the kernel for a port that is free on 0.0.0.0 right now,
// so a test that needs "a free preferred port" does not depend on what else
// this machine happens to be running.
func freeHostPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// claimPortIn stores a component holding port in the given phase.
func claimPortIn(t *testing.T, st *fakeStore, id string, port int, phase runtime.Phase) {
	t.Helper()
	if err := st.SaveComponent(&Component{
		ID:     id,
		Spec:   ComponentSpec{Namespace: "default", Name: id, Image: "img:latest", Ports: []runtime.PortMapping{fixed(port, 80)}},
		Status: ComponentStatus{Phase: phase, DesiredState: DesiredRunning},
	}); err != nil {
		t.Fatal(err)
	}
}

// claimPort stores a running component that holds port, as another account's
// component on the same node would.
func claimPort(t *testing.T, st *fakeStore, id string, port int) {
	t.Helper()
	if err := st.SaveComponent(&Component{
		ID:     id,
		Spec:   ComponentSpec{Namespace: "default", Name: id, Image: "img:latest", Ports: []runtime.PortMapping{fixed(port, 80)}},
		Status: ComponentStatus{Phase: runtime.PhaseRunning, DesiredState: DesiredRunning},
	}); err != nil {
		t.Fatal(err)
	}
}

func preferred(port, container int) runtime.PortMapping {
	return runtime.PortMapping{ContainerPort: container, HostPort: port, AutoHost: true}
}

// The create path (Deploy) honours a free preferred port and replaces one
// another component claims; both come back marked AutoAssigned.
func TestDeployPreferredPort(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	claimPort(t, st, "other", testLow+10)

	got, err := s.Deploy(ctx, ComponentSpec{Name: "moved", Image: "img:latest", Ports: []runtime.PortMapping{preferred(testLow+10, 8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if p := got.Spec.Ports[0]; p.HostPort == testLow+10 || p.HostPort == 0 || !p.AutoAssigned {
		t.Errorf("claimed preference gave %+v, want another port marked auto-assigned", p)
	}

	want := freeHostPort(t)
	free, err := s.Deploy(ctx, ComponentSpec{Name: "kept", Image: "img:latest", Ports: []runtime.PortMapping{preferred(want, 8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if p := free.Spec.Ports[0]; p.HostPort != want || !p.AutoAssigned {
		t.Errorf("free preference gave %+v, want %d auto-assigned", p, want)
	}
	stored, _ := st.GetComponent(free.ID)
	if !stored.Spec.Ports[0].AutoAssigned {
		t.Error("AutoAssigned not persisted with the spec")
	}

	pinned, err := s.Deploy(ctx, ComponentSpec{Name: "pinned", Image: "img:latest", Ports: []runtime.PortMapping{fixed(testLow+30, 80)}})
	if err != nil {
		t.Fatal(err)
	}
	if p := pinned.Spec.Ports[0]; p != fixed(testLow+30, 80) {
		t.Errorf("pinned port changed to %+v", p)
	}
}

// The replace path (Upsert → resolveAutoPortsFor): a component that carries a
// port another component now holds — restored from another node by an older
// release, with the number pinned — gets a new port on its next auto deploy
// instead of failing with a port conflict forever.
func TestUpsertGivesUpAReusedPortAnotherComponentHolds(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	app, err := s.Deploy(ctx, ComponentSpec{Name: "app", Image: "img:v1", Ports: []runtime.PortMapping{fixed(testLow+5, 8080)}})
	if err != nil {
		t.Fatal(err)
	}
	claimPort(t, st, "other", testLow+5)
	// The component being replaced is the one that never started here.
	markFailedNoContainer(t, st, app.ID)

	up, _, err := s.Upsert(ctx, ComponentSpec{Name: "app", Image: "img:v2", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if up.ID != app.ID {
		t.Fatalf("upsert made a new component")
	}
	if p := up.Spec.Ports[0]; p.HostPort == testLow+5 || p.HostPort == 0 || !p.AutoAssigned {
		t.Errorf("upsert kept %+v, want a port other than the claimed %d", p, testLow+5)
	}

	// Unclaimed, the same path keeps the port: stability still holds.
	again, _, err := s.Upsert(ctx, ComponentSpec{Name: "app", Image: "img:v3", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if again.Spec.Ports[0].HostPort != up.Spec.Ports[0].HostPort {
		t.Errorf("redeploy moved %d -> %d", up.Spec.Ports[0].HostPort, again.Spec.Ports[0].HostPort)
	}
}

// Reserve resolves through the same rules.
func TestReservePreferredPort(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	claimPort(t, st, "other", testLow+10)
	c, reserved, err := s.Reserve(ctx, ComponentSpec{Name: "api", Ports: []runtime.PortMapping{preferred(testLow+10, 8080)}})
	if err != nil || !reserved {
		t.Fatalf("reserve: %v reserved=%v", err, reserved)
	}
	if p := c.Spec.Ports[0]; p.HostPort == testLow+10 || !p.AutoAssigned {
		t.Errorf("reserved %+v, want another port marked auto-assigned", p)
	}
}

func markFailedNoContainer(t *testing.T, st *fakeStore, id string) {
	t.Helper()
	c, err := st.GetComponent(id)
	if err != nil {
		t.Fatal(err)
	}
	c.Status.Phase, c.Status.ContainerID = runtime.PhaseFailed, ""
	if err := st.SaveComponent(c); err != nil {
		t.Fatal(err)
	}
}

// A healthy running owner of an auto port keeps it on redeploy even when a
// record that never started — a failed restore that pinned the same number —
// claims it too. Only the broken one may move.
func TestRunningOwnerIsNotDisplacedByAFailedClaim(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	owner, err := s.Deploy(ctx, ComponentSpec{Name: "owner", Image: "img:v1", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	held := owner.Spec.Ports[0].HostPort
	claimPortIn(t, st, "broken", held, runtime.PhaseFailed)

	up, _, err := s.Upsert(ctx, ComponentSpec{Name: "owner", Image: "img:v2", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := up.Spec.Ports[0].HostPort; got != held {
		t.Errorf("running owner moved from %d to %d because a failed record claims it", held, got)
	}
}

// A running component keeps its port in the replace path even if another
// live component claims the same number: it is the one serving on it.
func TestRunningComponentKeepsItsPortAgainstALiveClaim(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	owner, err := s.Deploy(ctx, ComponentSpec{Name: "owner", Image: "img:v1", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	held := owner.Spec.Ports[0].HostPort
	claimPortIn(t, st, "other", held, runtime.PhaseRunning)

	up, _, err := s.Upsert(ctx, ComponentSpec{Name: "owner", Image: "img:v2", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := up.Spec.Ports[0].HostPort; got != held {
		t.Errorf("running component moved from %d to %d", held, got)
	}
}

func TestLiveHostPorts(t *testing.T) {
	var comps []*Component
	for i, ph := range []runtime.Phase{runtime.PhaseRunning, runtime.PhaseCreating, runtime.PhasePending,
		runtime.PhaseExited, runtime.PhaseFailed, runtime.PhaseRemoved} {
		comps = append(comps, &Component{ID: string(ph), Spec: ComponentSpec{Ports: []runtime.PortMapping{fixed(41000+i, 80)}},
			Status: ComponentStatus{Phase: ph}})
	}
	live := liveHostPorts(comps, string(runtime.PhaseCreating))
	want := map[int]bool{41000: true, 41002: true}
	if len(live) != len(want) || !live[41000] || !live[41002] {
		t.Errorf("live = %v, want %v (Running and Pending; Creating excluded as self)", live, want)
	}
}

// The same holds for an owner that is stopped: a Failed record is not live, so
// it never pushes anyone off a port. (A running owner is covered twice — by
// this rule and by keeping a running component's port outright.)
func TestStoppedOwnerIsNotDisplacedByAFailedClaim(t *testing.T) {
	s, st := reservingService(t)
	ctx := context.Background()
	owner, err := s.Deploy(ctx, ComponentSpec{Name: "owner", Image: "img:v1", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	held := owner.Spec.Ports[0].HostPort
	c, _ := st.GetComponent(owner.ID)
	c.Status.Phase = runtime.PhaseExited
	if err := st.SaveComponent(c); err != nil {
		t.Fatal(err)
	}
	claimPortIn(t, st, "broken", held, runtime.PhaseFailed)

	up, _, err := s.Upsert(ctx, ComponentSpec{Name: "owner", Image: "img:v2", Ports: []runtime.PortMapping{auto(8080)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := up.Spec.Ports[0].HostPort; got != held {
		t.Errorf("stopped owner moved from %d to %d because a failed record claims it", held, got)
	}
}
