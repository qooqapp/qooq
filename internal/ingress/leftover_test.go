package ingress

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/qooqapp/qooq/internal/core"
	"github.com/qooqapp/qooq/internal/runtime"
	"github.com/qooqapp/qooq/internal/runtime/process"
	"github.com/qooqapp/qooq/internal/store/bbolt"
)

func newProcessService(t *testing.T) *core.Service {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := bbolt.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rt, err := process.New(filepath.Join(t.TempDir(), "proc"), log)
	if err != nil {
		t.Fatalf("init process runtime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return core.NewService(rt, st, "process", "", log)
}

func deploySleeper(t *testing.T, svc *core.Service, name string) *core.Component {
	t.Helper()
	c, err := svc.Deploy(context.Background(), core.ComponentSpec{
		Name:          name,
		Image:         "/bin/sleep",
		Command:       []string{"60"},
		RestartPolicy: core.RestartPolicyAlways,
	})
	if err != nil {
		t.Fatalf("deploy %s: %v", name, err)
	}
	t.Cleanup(func() { _, _ = svc.Stop(context.Background(), c.ID) })
	return c
}

// A daemon started without -ingress stops the proxy an earlier run left
// running, and leaves every other component alone.
func TestStopLeftoverStopsOnlyTheProxy(t *testing.T) {
	svc := newProcessService(t)
	ctx := context.Background()
	proxy := deploySleeper(t, svc, ComponentName)
	app := deploySleeper(t, svc, "web")

	StopLeftover(ctx, svc, slog.New(slog.NewTextHandler(io.Discard, nil)))

	got, err := svc.Get(ctx, proxy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status.DesiredState != core.DesiredStopped || got.Status.Phase != runtime.PhaseExited {
		t.Fatalf("proxy: desired=%s phase=%s, want stopped/exited", got.Status.DesiredState, got.Status.Phase)
	}
	other, err := svc.Get(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if other.Status.DesiredState != core.DesiredRunning {
		t.Fatalf("app: desired=%s, want running", other.Status.DesiredState)
	}

	// The next run with -ingress upserts the proxy, which brings it back.
	back, _, err := svc.Upsert(ctx, core.ComponentSpec{
		Name: ComponentName, Image: "/bin/sleep", Command: []string{"60"}, RestartPolicy: core.RestartPolicyAlways,
	})
	if err != nil {
		t.Fatal(err)
	}
	if back.ID != proxy.ID || back.Status.DesiredState != core.DesiredRunning {
		t.Fatalf("upsert after stop: id=%s desired=%s, want %s running", back.ID, back.Status.DesiredState, proxy.ID)
	}
}

// Nothing to stop is not an error, and a proxy already stopped stays as it is.
func TestStopLeftoverWithoutAProxy(t *testing.T) {
	svc := newProcessService(t)
	deploySleeper(t, svc, "web")
	StopLeftover(context.Background(), svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	StopLeftover(context.Background(), svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
