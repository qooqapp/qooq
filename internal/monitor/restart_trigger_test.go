package monitor

import (
	"testing"
	"time"

	"github.com/qooqapp/qooq/internal/core"
	"github.com/qooqapp/qooq/internal/runtime"
)

// seedProbed stores a component whose record names current as its container,
// with an exec probe that restarts after one failure.
func seedProbed(t *testing.T, st core.Store, current string) *core.Component {
	t.Helper()
	comp := &core.Component{
		ID: "comp-1",
		Spec: core.ComponentSpec{
			Name: "comp-1",
			HealthCheck: &core.HealthCheck{
				Type:             core.HealthCheckExec,
				ExecCommand:      []string{"true"},
				IntervalSeconds:  1,
				TimeoutSeconds:   1,
				FailureThreshold: 1,
			},
		},
		Status: core.ComponentStatus{ContainerID: current, DesiredState: core.DesiredRunning, Phase: runtime.PhaseRunning},
	}
	if err := st.SaveComponent(comp); err != nil {
		t.Fatal(err)
	}
	return comp
}

// The health checker of a container an upsert has since replaced keeps
// probing until its stop arrives; when its failures reach the threshold the
// record already names the new container. Its restart must not land there —
// the watcher reads RestartCount=1 as "the new version crashed" and rolls it
// back. The control case (record still names the probed container) proves the
// checker does reach the restart manager.
func TestHealthRestartOfAReplacedContainerDoesNotHitTheNewOne(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current string
		want    int
	}{
		{"replaced", "c-new", 0},
		{"still current", "c-old", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &fakeRuntime{execExit: func(n int) int {
				if n == 1 {
					return 0 // healthy once, so failures count
				}
				return 1
			}}
			svc, st := newTestServiceAndStore(t, rt)
			comp := seedProbed(t, st, tc.current)
			m := newTestMonitor(t, rt, svc)

			m.startHealthCheck("c-old", comp.ID)
			pollUntil(t, 5*time.Second, "health checker never reached its restart decision", func() bool {
				m.healthMu.Lock()
				defer m.healthMu.Unlock()
				_, running := m.healthChecks["c-old"]
				return !running && rt.execCallCount() >= 2
			})

			got, err := st.GetComponent(comp.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status.RestartCount != tc.want {
				t.Errorf("RestartCount = %d, want %d", got.Status.RestartCount, tc.want)
			}
		})
	}
}

// A die event about a replaced container must not schedule a restart of the
// one that replaced it.
func TestDieOfAReplacedContainerDoesNotRestartTheNewOne(t *testing.T) {
	rt := &fakeRuntime{}
	svc, st := newTestServiceAndStore(t, rt)
	comp := seedProbed(t, st, "c-new")
	m := newTestMonitor(t, rt, svc)

	m.dispatch(runtime.Event{
		ContainerID: "c-old",
		Action:      "die",
		ExitCode:    1,
		Labels:      map[string]string{core.LabelComponentID: comp.ID},
	})

	got, _ := st.GetComponent(comp.ID)
	if got.Status.RestartCount != 0 || !got.Status.BackoffUntil.IsZero() {
		t.Errorf("restart scheduled for c-new over c-old's die: restart_count=%d", got.Status.RestartCount)
	}
}
