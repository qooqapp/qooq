package watcher

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/client"
)

// The stack's failure budget is spent only by a pass that tried to build a
// project and failed because of the repository — the same rule a target
// outside a stack follows (buildgiveup.go). Before this, a pass that sat out a
// failed revision's retry backoff, or one where qooqd itself did not answer,
// counted too, and a stack paused itself in minutes.

const apiThenWebStack = `
version: 1
stack: acme
projects:
  api:
    repo: https://example.test/api.git
  web:
    repo: https://example.test/web.git
    depends_on:
      - api
`

// dockerfileRepo is a local repository holding just a Dockerfile, so the
// pipeline gets as far as asking qooqd to build it.
func dockerfileRepo(t *testing.T) (url, branch, head string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if _, err := wt.Add("Dockerfile"); err != nil {
		t.Fatal(err)
	}
	hash, err := wt.Commit("init", &git.CommitOptions{
		Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := repo.Head()
	return "file://" + dir, ref.Name().Short(), hash.String()
}

// buildAnswering is a qooqd whose image builds all fail with status.
func buildAnswering(t *testing.T, status int) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/images/build" {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"no"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

// runStackPass is deployStack's walk and bookkeeping: everything after the
// manifest has been fetched and the project targets reconciled.
func runStackPass(t *testing.T, w *Watcher, stack *Stack) map[string]projectOutcome {
	t.Helper()
	r, err := parseStackManifest([]byte(apiThenWebStack))
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]*Target{}
	outcomes := w.walkProjects(t.Context(), stack, r, targets)
	w.finishDeploy(stack, r, targets, outcomes, nil)
	return outcomes
}

func newFailCountStack(t *testing.T, w *Watcher) *Stack {
	t.Helper()
	stack := &Stack{Name: "acme", RepoURL: "file:///stack", Branch: "main"}
	if err := createStack(w.db, stack); err != nil {
		t.Fatal(err)
	}
	return stack
}

func TestAStackPassThatBuiltNothingIsNotAFailure(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: buildAnswering(t, http.StatusInternalServerError)}
	stack := newFailCountStack(t, w)
	url, branch, head := dockerfileRepo(t)
	api := seedProjectTarget(t, w.db, stack.Name, "api", func(tg *Target) {
		tg.RepoURL, tg.Branch, tg.Dockerfile, tg.ManifestPath = url, branch, "Dockerfile", "-"
		// This revision failed a moment ago and is waiting out its backoff.
		tg.LastBuildStatus = BuildStatusFailed
		tg.LastBuildRevision = head
		tg.LastBuildAt = time.Now()
		tg.LastBuildError = "build image: no"
		tg.ConsecutiveFailures = defaultMaxFailures - 1
	})
	seedProjectTarget(t, w.db, stack.Name, "web", nil)

	outcomes := runStackPass(t, w, stack)

	if outcomes["api"] != projectHeld {
		t.Errorf("api = %q, want held: nothing was built this pass", outcomes["api"])
	}
	if outcomes["web"] != projectSkipped {
		t.Errorf("web = %q, want skipped: what it depends on did not deploy", outcomes["web"])
	}
	if got := reloadTarget(t, w.db, api.ID); got.ConsecutiveFailures != defaultMaxFailures-1 {
		t.Errorf("consecutive_failures = %d, want %d: a pass that built nothing spent the budget",
			got.ConsecutiveFailures, defaultMaxFailures-1)
	}
	if got, _ := getStackByName(w.db, stack.Name); got.Status == StackStatusPaused {
		t.Errorf("stack paused (%q) by a pass that built nothing", got.PausedReason)
	}
}

func TestAStackFailureQooqCausedIsNotCounted(t *testing.T) {
	// qooqd is up, its container runtime is not: no repository causes that.
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: buildAnswering(t, http.StatusServiceUnavailable)}
	stack := newFailCountStack(t, w)
	url, branch, _ := dockerfileRepo(t)
	api := seedProjectTarget(t, w.db, stack.Name, "api", func(tg *Target) {
		tg.RepoURL, tg.Branch, tg.Dockerfile, tg.ManifestPath = url, branch, "Dockerfile", "-"
		tg.ConsecutiveFailures = defaultMaxFailures - 1
	})
	seedProjectTarget(t, w.db, stack.Name, "web", nil)

	outcomes := runStackPass(t, w, stack)

	got := reloadTarget(t, w.db, api.ID)
	if got.LastBuildStatus != BuildStatusFailed {
		t.Fatalf("status = %q, want failed: the build did not happen (outcome %q)", got.LastBuildStatus, outcomes["api"])
	}
	if outcomes["api"] != projectHeld {
		t.Errorf("api = %q, want held", outcomes["api"])
	}
	if got.ConsecutiveFailures != defaultMaxFailures-1 {
		t.Errorf("consecutive_failures = %d, want %d: qooqd's runtime being down is no evidence about the repository",
			got.ConsecutiveFailures, defaultMaxFailures-1)
	}
	if st, _ := getStackByName(w.db, stack.Name); st.Status == StackStatusPaused {
		t.Errorf("stack paused (%q) over qooqd's own failure", st.PausedReason)
	}
}

// And the direction that keeps the budget meaningful: a build that fails on
// the repository still counts, and still pauses the stack at the limit.
func TestAStackBuildTheRepositoryBrokeStillCounts(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: buildAnswering(t, http.StatusInternalServerError)}
	stack := newFailCountStack(t, w)
	url, branch, _ := dockerfileRepo(t)
	api := seedProjectTarget(t, w.db, stack.Name, "api", func(tg *Target) {
		tg.RepoURL, tg.Branch, tg.Dockerfile, tg.ManifestPath = url, branch, "Dockerfile", "-"
		tg.ConsecutiveFailures = defaultMaxFailures - 1
	})
	seedProjectTarget(t, w.db, stack.Name, "web", nil)

	outcomes := runStackPass(t, w, stack)

	if outcomes["api"] != projectFailed {
		t.Errorf("api = %q, want failed", outcomes["api"])
	}
	if got := reloadTarget(t, w.db, api.ID); got.ConsecutiveFailures != defaultMaxFailures {
		t.Errorf("consecutive_failures = %d, want %d", got.ConsecutiveFailures, defaultMaxFailures)
	}
	if st, _ := getStackByName(w.db, stack.Name); st.Status != StackStatusPaused {
		t.Errorf("stack status = %q, want paused: the repository fails every time", st.Status)
	}
}
