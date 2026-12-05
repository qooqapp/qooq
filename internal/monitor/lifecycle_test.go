package monitor

import (
	"testing"

	"github.com/qooqapp/qooq/internal/core"
	"github.com/qooqapp/qooq/internal/runtime"
)

// The ingress resyncs its routes on this hook, so it must fire for every
// start and stop — and only after HandleEvent has saved the new phase, which
// is what the resync reads.
func TestLifecycleHookFiresOnStartAndStop(t *testing.T) {
	svc, st := newTestServiceAndStore(t, &fakeRuntime{})
	if err := st.SaveComponent(&core.Component{ID: "comp-1", Spec: core.ComponentSpec{Name: "comp-1"},
		Status: core.ComponentStatus{ContainerID: "c1", Phase: runtime.PhaseExited}}); err != nil {
		t.Fatal(err)
	}
	m := newTestMonitor(t, &fakeRuntime{}, svc)

	var phases []runtime.Phase
	m.OnLifecycle(func() {
		c, err := st.GetComponent("comp-1")
		if err != nil {
			t.Fatal(err)
		}
		phases = append(phases, c.Status.Phase)
	})

	labels := map[string]string{core.LabelComponentID: "comp-1"}
	m.dispatch(runtime.Event{ContainerID: "c1", Action: "start", Labels: labels})
	m.dispatch(runtime.Event{ContainerID: "c1", Action: "exec_start", Labels: labels})
	m.dispatch(runtime.Event{ContainerID: "c1", Action: "stop", Labels: labels})

	if len(phases) != 2 {
		t.Fatalf("hook fired %d times, want 2 (start and stop, not exec_start)", len(phases))
	}
	if phases[0] != runtime.PhaseRunning {
		t.Fatalf("on start the hook saw phase %q: it ran before the phase was saved", phases[0])
	}
}

// A container of another qooqd instance is invisible here, hook included.
func TestLifecycleHookIgnoresOtherInstances(t *testing.T) {
	m := newTestMonitor(t, &fakeRuntime{}, mustService(t))
	fired := 0
	m.OnLifecycle(func() { fired++ })
	m.dispatch(runtime.Event{ContainerID: "x", Action: "start",
		Labels: map[string]string{core.LabelComponentID: "c", core.LabelInstance: "someone-else"}})
	if fired != 0 {
		t.Fatalf("hook fired for another instance's container")
	}
}
