package watcher

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A remote that accepts the request and never answers no longer holds a
// fetch forever: ls-remote and clone both give up at git.clone_timeout and
// say so. (An offline target: the timeout is not tenant-only.)
func TestGitFetchGivesUpAtTheCloneTimeout(t *testing.T) {
	release := make(chan struct{})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); hs.Close() })

	ga := gitAuth{fetchTimeout: 300 * time.Millisecond}
	tg := &Target{Name: "slow", RepoURL: hs.URL + "/repo", Branch: "main"}
	for name, fetch := range map[string]func() error{
		"ls-remote": func() error { _, err := ResolveRemoteHead(tg, ga); return err },
		"clone":     func() error { _, err := cloneBranch(tg, t.TempDir(), ga); return err },
	} {
		start := time.Now()
		done := make(chan error, 1)
		go func() { done <- fetch() }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "git.clone_timeout") {
				t.Errorf("%s: err = %v, want a timeout naming git.clone_timeout", name, err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("%s: took %s", name, d)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still waiting after 10s", name)
		}
	}
}

// A tenant's clone stops once it has downloaded git.max_clone_bytes, with an
// error that says so; under the cap it clones as before, and the operator's
// own clones are not capped at all.
func TestTenantCloneIsCappedInSize(t *testing.T) {
	hs, _ := gitHTTPServer(t)
	old := checkDialAddress
	checkDialAddress = func(string, string) error { return nil }
	t.Cleanup(func() { checkDialAddress = old })

	_, err := cloneBranch(tenantTarget(hs.URL+"/repo"), t.TempDir(), gitAuth{maxCloneBytes: 200})
	if err == nil || !strings.Contains(err.Error(), "git.max_clone_bytes") {
		t.Fatalf("tenant clone over the cap: err = %v, want the size refusal", err)
	}
	if _, err := cloneBranch(tenantTarget(hs.URL+"/repo"), t.TempDir(), gitAuth{maxCloneBytes: 10 << 20}); err != nil {
		t.Fatalf("tenant clone under the cap: %v", err)
	}
	offline := &Target{Name: "own", RepoURL: hs.URL + "/repo", Branch: "master"}
	if _, err := cloneBranch(offline, t.TempDir(), gitAuth{maxCloneBytes: 200}); err != nil {
		t.Fatalf("operator clone was capped: %v", err)
	}
}

// bombRepoServer serves, over git's smart http, one commit holding a file of
// size zero bytes (a packfile of a few KB) and a submodule entry.
func bombRepoServer(t *testing.T, size int64) *httptest.Server {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q", "-b", "master")
	f, err := os.Create(filepath.Join(dir, "zeros.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, ".gitmodules"),
		[]byte("[submodule \"sub\"]\n\tpath = sub\n\turl = https://example.invalid/sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "zeros.bin", ".gitmodules")
	run("update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,sub")
	run("commit", "-q", "-m", "bomb")
	backend := &cgi.Handler{Path: gitBin, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	hs := httptest.NewServer(backend)
	t.Cleanup(hs.Close)
	return hs
}

// The download cap alone let a few KB of packfile check out as gigabytes. A
// tenant's clone is now measured before anything is written: over
// git.max_clone_bytes the clone fails naming the setting and the file is
// never written; under it the checkout happens as before, submodule entry
// and all. The operator's own clones are not measured.
func TestTenantCheckoutIsCappedByTheSizeOfItsFiles(t *testing.T) {
	const size = 24 << 20
	hs := bombRepoServer(t, size)
	old := checkDialAddress
	checkDialAddress = func(string, string) error { return nil }
	t.Cleanup(func() { checkDialAddress = old })
	ga := gitAuth{maxCloneBytes: 4 << 20} // well above the download, well below the files

	dest := t.TempDir()
	_, err := cloneBranch(tenantTarget(hs.URL+"/repo"), dest, ga)
	if err == nil || !strings.Contains(err.Error(), "git.max_clone_bytes") || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("tenant clone whose files exceed the cap: err = %v, want the checkout size refusal", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "zeros.bin")); !os.IsNotExist(err) {
		t.Errorf("zeros.bin was written despite the refusal (stat err = %v)", err)
	}

	own := t.TempDir()
	offline := &Target{Name: "own", RepoURL: hs.URL + "/repo", Branch: "master"}
	if _, err := cloneBranch(offline, own, ga); err != nil {
		t.Fatalf("operator clone was capped: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(own, "zeros.bin")); err != nil || fi.Size() != size {
		t.Fatalf("operator checkout: %v %v", fi, err)
	}

	under := t.TempDir()
	if _, err := cloneBranch(tenantTarget(hs.URL+"/repo"), under, gitAuth{maxCloneBytes: 64 << 20}); err != nil {
		t.Fatalf("tenant clone under the cap: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(under, "zeros.bin")); err != nil || fi.Size() != size {
		t.Fatalf("tenant checkout under the cap: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(under, ".gitmodules")); err != nil {
		t.Errorf("tenant checkout under the cap is missing .gitmodules: %v", err)
	}
}
