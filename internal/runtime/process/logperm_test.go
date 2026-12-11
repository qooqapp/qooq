//go:build unix

package process

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// meta.json carries the spec's env (secrets included) and a process's output
// carries whatever the app prints, so these files are for the user running
// qooqd (who is also the process's user) only — including a log an older
// qooqd left behind world-readable.
func TestProcessLogsAreOwnerOnly(t *testing.T) {
	a, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := a.CreateContainer(ctx, runtime.ContainerSpec{Name: "web", Image: "/bin/sh", Command: []string{"-c", "echo hi"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.RemoveContainer(context.Background(), id, true) })

	dir := filepath.Join(a.dir, string(id))
	old := filepath.Join(dir, "stdout.log")
	if err := os.WriteFile(old, []byte("from before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A stderr log over the limit, from an older qooqd: rotated to .old
	// on start, which must not keep the old mode.
	big, err := os.OpenFile(filepath.Join(dir, "stderr.log"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(maxLogBytes + 1); err != nil {
		t.Fatal(err)
	}
	big.Close()
	if err := os.Chmod(filepath.Join(dir, "stderr.log"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"stdout.log", "stderr.log", "stderr.log.old", "meta.json"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s mode = %o, want 600", name, perm)
		}
	}
}
