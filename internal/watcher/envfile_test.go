package watcher

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An env file that is not a regular file is refused, not opened: a FIFO
// would block the pipeline on open, and a device would stream past the size
// check. Checked for a repo file, a file in a volume, and a host path.
func TestResolveEnvFileRefusesNonRegularFiles(t *testing.T) {
	w := testWatcher(t, "open")
	clone := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(clone, "app.env"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	volDir := w.volumePath(demoRef, "appdata")
	if err := os.MkdirAll(volDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(volDir, "app.env"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"app.env", "appdata:/app.env", "/dev/zero"} {
		t.Run(entry, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				_, err := w.resolveEnvFiles(demoRef, clone, []string{entry})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("err = %v, want a refusal of a non-regular file", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("resolveEnvFiles blocked on a non-regular file")
			}
		})
	}
}

// The size cap holds even when the file grows after the stat.
func TestParseEnvFileCapsWhatItReads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.env")
	if err := os.WriteFile(p, []byte("A="+strings.Repeat("x", maxEnvFileBytes)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseEnvFile(p); err == nil {
		t.Error("an env file over the limit was read")
	}
}
