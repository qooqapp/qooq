//go:build unix

package process

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A process is repository code: it must not inherit qooqd's QOOQ_ variables
// (tokens among them), while what its own spec sets still reaches it.
func TestProcessDoesNotInheritQooqEnv(t *testing.T) {
	t.Setenv("QOOQ_CONTROL_TOKEN", "qct_must-not-leak")
	t.Setenv("QOOQ_TOKEN", "daemon-token")
	t.Setenv("QOOQ_TEST_PLAIN", "x")

	got := strings.Join(mergeEnv(nil), "\n")
	if strings.Contains(got, "QOOQ_") {
		t.Errorf("mergeEnv(nil) kept a QOOQ_ variable:\n%s", got)
	}
	if !strings.Contains(strings.Join(mergeEnv(map[string]string{"QOOQ_APP_MODE": "on"}), "\n"), "QOOQ_APP_MODE=on") {
		t.Error("a QOOQ_ name the spec sets was dropped")
	}

	// Through the real start path.
	a, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := a.CreateContainer(ctx, runtime.ContainerSpec{Name: "envcheck", Image: "/bin/sh",
		Command: []string{"-c", "env; echo END"}, Env: map[string]string{"APP_VAR": "kept"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.RemoveContainer(context.Background(), id, true) })
	if err := a.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.dir, string(id), "stdout.log")
	var out string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(path)
		if out = string(b); strings.Contains(out, "END") {
			break
		}
	}
	if !strings.Contains(out, "APP_VAR=kept") {
		t.Fatalf("the spec's env did not reach the process:\n%s", out)
	}
	if strings.Contains(out, "QOOQ_") {
		t.Errorf("the process saw a QOOQ_ variable:\n%s", out)
	}
}
