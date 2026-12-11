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

// syncManager is a Manager over a real process-runtime service, so sync runs
// its whole path up to the reload (which has no caddy to exec into here).
func syncManager(t *testing.T) (*Manager, *core.Service) {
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
	svc := core.NewService(rt, st, "process", "", log)
	m := New(svc, rt, Config{HTTPPort: 80}, log)
	m.configPath = filepath.Join(t.TempDir(), "caddy.json")
	return m, svc
}

// The attached and left maps are keyed by container id. Each entry has to go
// when its container does, or every redeploy leaves one behind for as long as
// the daemon runs.
func TestSyncForgetsContainersThatAreGone(t *testing.T) {
	m, svc := syncManager(t)
	ctx := context.Background()
	proxy := deploySleeper(t, svc, ComponentName)
	app, err := svc.Deploy(ctx, core.ComponentSpec{
		Name: "web", Image: "/bin/sleep", Command: []string{"60"},
		Ports: []runtime.PortMapping{{ContainerPort: 8080}},
	})
	if err != nil {
		t.Fatalf("deploy web: %v", err)
	}
	t.Cleanup(func() { _ = svc.Remove(context.Background(), app.ID) })
	key := proxy.Status.ContainerID + "/" + app.Status.ContainerID

	_ = m.sync(ctx) // the reload fails without caddy; the bookkeeping is done by then
	if !m.attached[key] || !m.left[app.Status.ContainerID] {
		t.Fatalf("after the first sync: attached=%v left=%v, want the web container in both", m.attached, m.left)
	}

	// An entry for a proxy container that has since been replaced.
	m.attached["replaced-proxy/"+app.Status.ContainerID] = true

	if err := svc.Remove(ctx, app.ID); err != nil {
		t.Fatalf("remove web: %v", err)
	}
	_ = m.sync(ctx)
	if len(m.attached) != 0 {
		t.Errorf("attached after the component was removed = %v, want empty", m.attached)
	}
	if m.left[app.Status.ContainerID] {
		t.Errorf("left still holds the removed container: %v", m.left)
	}
}
