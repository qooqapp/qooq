package core

import (
	"context"
	"errors"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A restart recreates the container from the stored spec, whose env still
// holds the address resolved at deploy time. If the restart restamped the
// advertise host, a component that crashed once after the machine's address
// changed would stop being reported stale while its env still names the old
// address.
func TestRestartKeepsTheAdvertiseHostTheEnvWasResolvedWith(t *testing.T) {
	rt := newFakeRuntime()
	rt.InspectContainerFunc = func(runtime.ContainerID) (runtime.ContainerStatus, error) {
		return runtime.ContainerStatus{}, errors.New("no such container")
	}
	st := newFakeStore()
	s := newTestService(rt, st)
	host := "10.0.0.1"
	s.SetAdvertiseHost(func() string { return host })

	comp := mustDeploy(t, s, "web")
	if got, _ := st.GetComponent(comp.ID); got.Status.AdvertiseHost != "10.0.0.1" {
		t.Fatalf("deploy stamped %q, want 10.0.0.1", got.Status.AdvertiseHost)
	}

	host = "10.0.0.2"
	for _, reason := range []string{RestartReasonCrash, RestartReasonDrift, RestartReasonHealth} {
		s.performRestart(context.Background(), comp.ID, reason)
		got, _ := st.GetComponent(comp.ID)
		if got.Status.LastRestartAt.IsZero() {
			t.Fatalf("%s: restart did not run", reason)
		}
		if got.Status.AdvertiseHost != "10.0.0.1" {
			t.Errorf("%s restart restamped AdvertiseHost to %q, want 10.0.0.1 (the env was not re-resolved)", reason, got.Status.AdvertiseHost)
		}
	}

	// A redeploy is what re-resolves the env, so it does take the new host.
	if _, _, err := s.Upsert(context.Background(), ComponentSpec{Name: "web", Image: "img:v2"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetComponent(comp.ID); got.Status.AdvertiseHost != "10.0.0.2" {
		t.Errorf("upsert left AdvertiseHost %q, want 10.0.0.2", got.Status.AdvertiseHost)
	}
}
