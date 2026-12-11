package watcher

import (
	"net/http"
	"net/http/httptest"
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
