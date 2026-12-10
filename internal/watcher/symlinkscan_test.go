package watcher

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qooqapp/qooq/pkg/client"
	"go.uber.org/zap"
)

// symlinkRepo commits files and symlinks (name -> literal target) into a fresh
// git repo and returns its file:// URL and branch.
func symlinkRepo(t *testing.T, files, links map[string]string) (url, branch string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := wt.Commit("init", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	return "file://" + dir, head.Name().Short()
}

// outsideVictim creates a file next to where clones land (os.TempDir), so a
// relative "../<dir>/victim" committed at a repo's root reaches it from the
// clone. It returns that relative target, the file's path, and its content.
func outsideVictim(t *testing.T) (relTarget, path, content string) {
	t.Helper()
	d, err := os.MkdirTemp("", "qooq-victim-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	path = filepath.Join(d, "victim")
	content = "TOP-SECRET-HOST-CONTENT: {[ not yaml"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return "../" + filepath.Base(d) + "/victim", path, content
}

func assertUntouched(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Errorf("outside file was rewritten: %q", got)
	}
	fi, _ := os.Stat(path)
	if !fi.ModTime().Equal(mtime) {
		t.Errorf("outside file mtime changed: %v -> %v", mtime, fi.ModTime())
	}
}

// fakeQooqd counts build requests and stops every pipeline at the build.
func fakeQooqd(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var builds atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/images/build":
			builds.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"stop"}`))
		case "/v1/system/capacity":
			_, _ = w.Write([]byte(`{"cpu_cores":8,"memory_bytes":17179869184,"arch":"amd64","os":"linux","runtime":"docker"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &builds
}

// A repo that commits symlinks pointing out of the clone fails the build at
// the clone, names the link, counts as the repo's failure, and never writes
// or reads the file outside.
func TestPipelineRefusesSymlinksOutOfTheRepo(t *testing.T) {
	rel, victim, content := outsideVictim(t)
	fi, _ := os.Stat(victim)
	mtime := fi.ModTime()

	cases := []struct {
		name  string
		files map[string]string
		links map[string]string
		link  string
	}{
		{
			name:  "generated Dockerfile overwrite",
			files: map[string]string{"qooq.yaml": "version: 1\napp: web\nbuild:\n  template: static-nginx\n", "index.html": "hi"},
			links: map[string]string{"Dockerfile.qooq-generated": rel},
			link:  "Dockerfile.qooq-generated",
		},
		{
			name:  "manifest read",
			files: map[string]string{"Dockerfile": "FROM scratch\n"},
			links: map[string]string{"qooq.yaml": rel},
			link:  "qooq.yaml",
		},
		{
			name:  "manifest to a device",
			files: map[string]string{"Dockerfile": "FROM scratch\n"},
			links: map[string]string{"qooq.yaml": "/dev/zero"},
			link:  "qooq.yaml",
		},
		{
			name:  "detection read",
			files: map[string]string{"index.js": "x"},
			links: map[string]string{"package.json": rel},
			link:  "package.json",
		},
		{
			name:  "dangling link out",
			files: map[string]string{"Dockerfile": "FROM scratch\n"},
			links: map[string]string{"sub/x": "../../nope-does-not-exist"},
			link:  "sub/x",
		},
		{
			name:  "climbing out through a link to .",
			files: map[string]string{"Dockerfile": "FROM scratch\n"},
			links: map[string]string{"d": ".", "y": "d/../../nope"},
			link:  "y",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			url, branch := symlinkRepo(t, tc.files, tc.links)
			srv, builds := fakeQooqd(t)
			w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: client.New(srv.URL),
				baseRefresh: newBaseRefresher(time.Hour)}
			tg := &Target{Name: "web", ComponentName: "web", RepoURL: url, Branch: branch}
			if err := w.db.Create(tg).Error; err != nil {
				t.Fatal(err)
			}
			err := w.runPipeline(t.Context(), tg)
			if err == nil {
				t.Fatal("pipeline succeeded")
			}
			if !errors.Is(err, errSymlinkEscapes) {
				t.Fatalf("err = %v, want the source symlink check to refuse it", err)
			}
			if !strings.Contains(err.Error(), `"`+tc.link+`"`) {
				t.Errorf("err = %v, want it to name %q", err, tc.link)
			}
			if strings.Contains(err.Error(), "TOP-SECRET") {
				t.Errorf("err leaks the outside file: %v", err)
			}
			if isNotTheRepository(err) {
				t.Error("a symlink out of the repo is the repo's fault and must count toward giving up")
			}
			if builds.Load() != 0 {
				t.Error("a build was requested")
			}
			w.recordFailure(tg, err)
			if got := reloadTarget(t, w.db, tg.ID); got.ConsecutiveFailures != 1 || strings.Contains(got.LastBuildError, "TOP-SECRET") {
				t.Errorf("failures=%d err=%q", got.ConsecutiveFailures, got.LastBuildError)
			}
			assertUntouched(t, victim, content, mtime)
		})
	}
}

// Links that stay inside the repo — node_modules/.bin style, a linked
// directory, one that does not resolve yet — still build.
func TestPipelineKeepsSymlinksInsideTheRepo(t *testing.T) {
	url, branch := symlinkRepo(t,
		map[string]string{
			"Dockerfile":              "FROM scratch\nEXPOSE 8080\n",
			"node_modules/foo/cli.js": "x",
			"shared/conf.yaml":        "a: 1",
			"qooq.yaml":               "version: 1\napp: web\nbuild:\n  template: static-nginx\n",
			"public/index.html":       "hi",
		},
		map[string]string{
			"node_modules/.bin/foo": "../foo/cli.js",
			"conf":                  "shared",
			"dangling-inside":       "shared/not-yet",
		})
	srv, builds := fakeQooqd(t)
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: client.New(srv.URL),
		baseRefresh: newBaseRefresher(time.Hour)}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: url, Branch: branch}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	err := w.runPipeline(t.Context(), tg)
	if errors.Is(err, errSymlinkEscapes) {
		t.Fatalf("an inside link was refused: %v", err)
	}
	if builds.Load() != 1 {
		t.Fatalf("builds = %d, want the pipeline to reach the build (err %v)", builds.Load(), err)
	}
}

// The stack repo is cloned by its own path; it gets the same check.
func TestStackSyncRefusesSymlinksOutOfTheRepo(t *testing.T) {
	rel, victim, content := outsideVictim(t)
	fi, _ := os.Stat(victim)
	url, branch := symlinkRepo(t, nil, map[string]string{"qooq.stack.yaml": rel})
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	stack := &Stack{Name: "acme", RepoURL: url, Branch: branch}
	if err := createStack(w.db, stack); err != nil {
		t.Fatal(err)
	}
	_, err := w.syncStackManifest(stack)
	if !errors.Is(err, errSymlinkEscapes) || !strings.Contains(err.Error(), `"qooq.stack.yaml"`) {
		t.Fatalf("err = %v, want the stack repo's link refused by name", err)
	}
	if strings.Contains(err.Error(), "TOP-SECRET") {
		t.Errorf("err leaks the outside file: %v", err)
	}
	assertUntouched(t, victim, content, fi.ModTime())
}

// Second line, the write itself: with a link already sitting at the
// generated Dockerfile's name, nothing is written through it.
func TestWriteGeneratedDockerfileDoesNotFollowLinks(t *testing.T) {
	ctxDir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(ctxDir, generatedDockerfileName)); err != nil {
		t.Fatal(err)
	}
	if err := writeGeneratedDockerfile(ctxDir, "FROM evil\n"); err == nil {
		t.Error("wrote through a symlink")
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Errorf("victim = %q", got)
	}

	// A regular file of that name is the repo's own and is replaced.
	plain := t.TempDir()
	if err := os.WriteFile(filepath.Join(plain, generatedDockerfileName), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeGeneratedDockerfile(plain, "FROM new\n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(plain, generatedDockerfileName)); string(got) != "FROM new\n" {
		t.Errorf("got %q", got)
	}
}

// Second line, the manifest read: a qooq.yaml that leads out of the clone or
// to a device is refused without reading it.
func TestLoadManifestRefusesLinksAndDevices(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.yaml")
	if err := os.WriteFile(outside, []byte("version: 1\napp: TOP-SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"outside": outside, "device": "/dev/zero"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Symlink(target, filepath.Join(dir, "qooq.yaml")); err != nil {
				t.Fatal(err)
			}
			w := &Watcher{log: zap.NewNop()}
			done := make(chan error, 1)
			go func() {
				_, err := w.loadManifest(dir, &Target{Name: "web"})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("loadManifest accepted it")
				}
				if strings.Contains(err.Error(), "TOP-SECRET") {
					t.Errorf("err leaks the outside file: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("loadManifest is still reading")
			}
		})
	}
}

func TestCheckSourceSymlinks(t *testing.T) {
	mk := func(links map[string]string) string {
		dir := t.TempDir()
		for name, target := range links {
			p := filepath.Join(dir, name)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	bad := []map[string]string{
		{"a": "../x"},
		{"a": "/etc/passwd"},
		{"d/a": "../../x"},
		{"a": "b", "b": "../x"},
		{"loop1": "loop2", "loop2": "loop1"},
	}
	for _, links := range bad {
		if err := checkSourceSymlinks(mk(links)); !errors.Is(err, errSymlinkEscapes) {
			t.Errorf("%v: err = %v, want refused", links, err)
		}
	}
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "in"), 0o755)
	_ = os.Symlink(filepath.Join(root, "in"), filepath.Join(root, "abs-inside"))
	if err := checkSourceSymlinks(root); err != nil {
		t.Errorf("absolute link inside the root refused: %v", err)
	}
	good := []map[string]string{
		{"a": "b"},
		{"d/a": "../b"},
		{"d/a": "./x/../y"},
	}
	for _, links := range good {
		if err := checkSourceSymlinks(mk(links)); err != nil {
			t.Errorf("%v: %v", links, err)
		}
	}
}
