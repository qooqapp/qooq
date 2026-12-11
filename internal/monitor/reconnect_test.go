package monitor

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/qooqapp/qooq/internal/core"
	"github.com/qooqapp/qooq/internal/runtime"
)

// gapRuntime's first events stream breaks at once; a container starts while
// it is down (its start event is never delivered), and the second stream
// stays open.
type gapRuntime struct {
	*fakeRuntime
	mu        sync.Mutex
	subscribe int
	started   bool // the container has started (it is listed from now on)
}

func (g *gapRuntime) Events(ctx context.Context, _ runtime.Filter) (<-chan runtime.Event, <-chan error) {
	g.mu.Lock()
	g.subscribe++
	n := g.subscribe
	if n > 1 {
		g.started = true
	}
	g.mu.Unlock()
	events, errs := make(chan runtime.Event), make(chan error, 1)
	if n == 1 {
		errs <- errors.New("connection reset")
	}
	return events, errs
}

func (g *gapRuntime) ListContainers(ctx context.Context, _ runtime.Filter) ([]runtime.ContainerStatus, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.started {
		return nil, nil
	}
	return []runtime.ContainerStatus{{
		ID:     "c-gap",
		Phase:  runtime.PhaseRunning,
		Labels: map[string]string{core.LabelManaged: "true", core.LabelComponentID: "comp-1"},
	}}, nil
}

// A container that started while the events stream was down must get its
// stats stream and health checker once the stream is back.
func TestContainerStartedWhileEventsWereDownIsMonitored(t *testing.T) {
	rt := &gapRuntime{fakeRuntime: &fakeRuntime{}}
	svc, st := newTestServiceAndStore(t, rt)
	if err := st.SaveComponent(&core.Component{ID: "comp-1", Spec: core.ComponentSpec{
		Name: "comp-1",
		HealthCheck: &core.HealthCheck{
			Type: core.HealthCheckExec, ExecCommand: []string{"true"},
			IntervalSeconds: 1, TimeoutSeconds: 1, FailureThreshold: 3,
		},
	}}); err != nil {
		t.Fatal(err)
	}
	m := New(rt, svc, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Start(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	pollUntil(t, reconnectDelay+5*time.Second, "container started during the events gap was never picked up", func() bool {
		m.mu.Lock()
		_, streaming := m.streams["c-gap"]
		m.mu.Unlock()
		m.healthMu.Lock()
		_, probing := m.healthChecks["c-gap"]
		m.healthMu.Unlock()
		return streaming && probing
	})
}
