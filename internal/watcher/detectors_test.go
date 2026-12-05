package watcher

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.uber.org/zap"

	qm "github.com/qooqapp/qooq/pkg/manifest"
)

func writeCustomType(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "deno")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"detector.yaml":   "match:\n  any: [deno.json]\nport: 8000\nvars:\n  deno_version: \"2.1\"\n",
		"Dockerfile.tmpl": "FROM denoland/deno:{{.deno_version}}\nEXPOSE {{.port}}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The build renders a custom type's own template, and a built-in still
// renders from the embedded one beside it.
func TestBuildRendersACustomType(t *testing.T) {
	root := t.TempDir()
	writeCustomType(t, root)
	l := &detectorLoader{dir: root, log: zap.NewNop()}
	l.reload()
	t.Cleanup(func() { qm.UseDetectors(nil) })

	out, err := renderDockerfile("deno", map[string]string{"deno_version": "2.2"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if out != "FROM denoland/deno:2.2\nEXPOSE 8000\n" {
		t.Fatalf("rendered %q", out)
	}
	if _, err := renderDockerfile("go", nil, ""); err != nil {
		t.Fatalf("built-in next to a custom type: %v", err)
	}
}

// A directory that turns writable by others stops being used at the next
// reload; keeping the previous set would keep trusting what can no longer be
// trusted.
func TestReloadDropsTypesWhenTheDirIsNoLongerTheOwners(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	root := t.TempDir()
	writeCustomType(t, root)
	l := &detectorLoader{dir: root, log: zap.NewNop()}
	l.reload()
	t.Cleanup(func() { qm.UseDetectors(nil) })
	if len(qm.CurrentDetectors().Detectors) != 1 {
		t.Fatal("not loaded")
	}
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	l.reload()
	if n := len(qm.CurrentDetectors().Detectors); n != 0 {
		t.Fatalf("%d types still in use", n)
	}
}

// A watcher without detectors.dir has a nil loader; every call site reloads
// unconditionally, so that must be a no-op.
func TestNilLoaderIsANoOp(t *testing.T) {
	var l *detectorLoader
	l.reload()
}

// A generated manifest made from a custom type that no longer loads points at
// the detectors, not at the manifest, which was right.
func TestStoredManifestNamingAMissingTypeSaysWhereToLook(t *testing.T) {
	w := testWatcherWithDB(t)
	target := &Target{Name: "demo", ComponentName: "demo", ManifestPath: "qooq.yaml",
		GeneratedManifest: "version: 1\napp: demo\nbuild:\n  template: deno\n"}
	if err := w.db.Create(target).Error; err != nil {
		t.Fatal(err)
	}
	_, err := w.resolveManifest(target, writeRepo(t, map[string]string{"deno.json": "{}"}))
	if err == nil || !strings.Contains(err.Error(), "qooq detector ls") {
		t.Fatalf("err = %v", err)
	}
}
