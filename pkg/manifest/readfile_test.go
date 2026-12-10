package manifest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// detectWithin runs Detect with a deadline: following a link to /dev/zero
// would otherwise read forever.
func detectWithin(t *testing.T, dir string) *Detection {
	t.Helper()
	type res struct {
		d   *Detection
		err error
	}
	done := make(chan res, 1)
	go func() {
		d, err := Detect(dir, "app", "")
		done <- res{d, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.d
	case <-time.After(10 * time.Second):
		t.Fatal("Detect is still reading")
		return nil
	}
}

// Detection reads hint files out of a directory someone else wrote. A hint
// file that is a link out of it, or to a device, reads as absent.
func TestDetectDoesNotFollowLinksOutOfTheProject(t *testing.T) {
	outside := t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(dir, name, target string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	write(outside, "go.mod", "module x\n\ngo 1.97\n")
	write(outside, "Dockerfile", "FROM scratch\nEXPOSE 4321\n")
	write(outside, "package.json", `{"scripts":{"start":"bun run server.ts"},"dependencies":{"next":"1"}}`)

	t.Run("go.mod outside", func(t *testing.T) {
		dir := t.TempDir()
		link(dir, "go.mod", filepath.Join(outside, "go.mod"))
		d := detectWithin(t, dir)
		if v := d.Manifest.Build.TemplateVars["go_version"]; v == "1.97" {
			t.Error("read go.mod from outside the project")
		}
	})
	t.Run("go.mod to a device", func(t *testing.T) {
		dir := t.TempDir()
		link(dir, "go.mod", "/dev/zero")
		detectWithin(t, dir)
	})
	t.Run("Dockerfile outside", func(t *testing.T) {
		dir := t.TempDir()
		link(dir, "Dockerfile", filepath.Join(outside, "Dockerfile"))
		d := detectWithin(t, dir)
		if len(d.Manifest.Run.Ports) > 0 && d.Manifest.Run.Ports[0] == "4321" {
			t.Error("read the Dockerfile from outside the project")
		}
	})
	t.Run("package.json outside", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, "index.js", "x")
		link(dir, "package.json", filepath.Join(outside, "package.json"))
		d := detectWithin(t, dir)
		if d.Manifest.Build.TemplateVars["start_cmd"] == "npm start" {
			t.Errorf("read package.json from outside the project: kind=%s vars=%v", d.Kind, d.Manifest.Build.TemplateVars)
		}
	})
	t.Run("link inside still reads", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.Mkdir(filepath.Join(dir, "real"), 0o755)
		write(filepath.Join(dir, "real"), "go.mod", "module x\n\ngo 1.96\n")
		link(dir, "go.mod", "real/go.mod")
		d := detectWithin(t, dir)
		if v := d.Manifest.Build.TemplateVars["go_version"]; v != "1.96" {
			t.Errorf("go_version = %q, want 1.96 read through an inside link", v)
		}
	})
}

func TestReadRepoFileCapsSize(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), make([]byte, maxDetectFileBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readRepoFile(dir, "big"); err == nil {
		t.Error("read a file over the cap")
	}
}
