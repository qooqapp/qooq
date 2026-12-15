package watcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/client"
)

func historyOf(t *testing.T, w *Watcher, name string) []DeployHistory {
	t.Helper()
	rows, err := listDeployHistory(w.db, name, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func onlyRow(t *testing.T, w *Watcher, name string) DeployHistory {
	t.Helper()
	rows := historyOf(t, w, name)
	if len(rows) != 1 {
		t.Fatalf("%d history rows for %s, want 1: %+v", len(rows), name, rows)
	}
	return rows[0]
}

// newCommitRepo makes a one-commit repository with a Dockerfile, committed
// with the given message and author name.
func newCommitRepo(t *testing.T, message, author string) (url, branch, hash string) {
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
	h, err := wt.Commit(message, &git.CommitOptions{
		Author: &object.Signature{Name: author, Email: "dev@example.com", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	return "file://" + dir, head.Name().Short(), h.String()
}

// failingBuilds is a qooqd whose builds all fail.
func failingBuilds(t *testing.T) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/images/build" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"the build broke"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

// A build that fails is recorded once, with the commit it was building — its
// message and author read from the clone — and what caused it.
func TestAFailedBuildIsRecordedWithItsCommit(t *testing.T) {
	long := "Add the landing page\n\n" + strings.Repeat("x", 300)
	url, branch, hash := newCommitRepo(t, long, "alice")
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: failingBuilds(t)}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: url, Branch: branch,
		Dockerfile: "Dockerfile", ManifestPath: "-"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}

	if err := w.checkAndMaybeBuild(context.Background(), tg); err == nil {
		t.Fatal("the build was expected to fail")
	}

	row := onlyRow(t, w, "web")
	if row.Status != BuildStatusFailed || row.Trigger != triggerPoll || row.Actor != "" {
		t.Errorf("status=%q trigger=%q actor=%q", row.Status, row.Trigger, row.Actor)
	}
	if row.Revision != hash || row.Generation != 1 {
		t.Errorf("revision=%q generation=%d, want %s and 1", row.Revision, row.Generation, hash)
	}
	if !strings.HasPrefix(row.CommitMessage, "Add the landing page") || len([]rune(row.CommitMessage)) != commitMessageMax {
		t.Errorf("commit message = %q (%d runes)", row.CommitMessage, len([]rune(row.CommitMessage)))
	}
	if row.CommitAuthor != "alice" {
		t.Errorf("commit author = %q", row.CommitAuthor)
	}
	if row.ErrorSummary == "" || strings.Contains(row.ErrorSummary, "\n") {
		t.Errorf("error summary = %q", row.ErrorSummary)
	}
	if row.StartedAt == nil || row.FinishedAt.Before(*row.StartedAt) {
		t.Errorf("started=%v finished=%v", row.StartedAt, row.FinishedAt)
	}
}

// A remote that cannot be asked is not a deploy: nothing was attempted, and a
// remote that is down would otherwise add one row per poll.
func TestAFailedRemoteCheckIsNotRecorded(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file://" + t.TempDir() + "/missing", Branch: "main"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	if err := w.checkAndMaybeBuild(context.Background(), tg); err == nil {
		t.Fatal("resolving a missing repository was expected to fail")
	}
	if tg.LastBuildStatus != BuildStatusFailed {
		t.Fatalf("status = %q", tg.LastBuildStatus)
	}
	if rows := historyOf(t, w, "web"); len(rows) != 0 {
		t.Errorf("a failed check was recorded: %+v", rows)
	}
}

// recordSuccess writes the row and consumes the trigger that caused the build.
func TestASuccessfulBuildIsRecordedAndConsumesItsTrigger(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file:///x", Branch: "main",
		ForceRebuild: true, BuildTrigger: triggerBranch, BuildActor: "alice"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w.setBuilding(tg, "abc1234def")
	noteImage(tg, "web:abc1234")
	if err := w.recordSuccess(tg, "abc1234def"); err != nil {
		t.Fatal(err)
	}

	row := onlyRow(t, w, "web")
	if row.Status != BuildStatusSuccess || row.Trigger != triggerBranch || row.Actor != "alice" ||
		row.Revision != "abc1234def" || row.ImageRef != "web:abc1234" || row.ErrorSummary != "" {
		t.Errorf("row = %+v", row)
	}
	got := reload(t, w, tg.ID)
	if got.ForceRebuild || got.BuildTrigger != "" || got.BuildActor != "" {
		t.Errorf("trigger not consumed: force=%v trigger=%q actor=%q", got.ForceRebuild, got.BuildTrigger, got.BuildActor)
	}
}

// A stack project that deployed and then never became ready is one deploy
// that failed, not a success followed by a second row.
func TestAFailureAfterTheSameAttemptSucceededUpdatesItsRow(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file:///x", Branch: "main"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w.setBuilding(tg, "abc")
	if err := w.recordSuccess(tg, "abc"); err != nil {
		t.Fatal(err)
	}
	w.recordFailure(tg, errors.New("deployed, but never became ready: timed out"))

	row := onlyRow(t, w, "web")
	if row.Status != BuildStatusFailed || !strings.Contains(row.ErrorSummary, "never became ready") {
		t.Errorf("row = %+v", row)
	}
}

// The CI deploy endpoint: trigger "image", the actor from the request, the
// digest as the revision — and a version that did not start is a failure.
func TestAnImageDeployIsRecordedWithItsActor(t *testing.T) {
	quickTimeouts(t, time.Second, time.Second, 5*time.Millisecond)
	quickStable(t, 20*time.Millisecond)
	d := &imageDaemon{image: "registry.local/app:1.0", previous: "registry.local/app:0.9",
		digests: map[string]string{
			"registry.local/app:2.0": "sha256:bbbbbbbbbb",
			"registry.local/app:bad": "sha256:cccccccccc",
		},
		broken: map[string]bool{"registry.local/app:bad": true}}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop()}
	imageTarget(t, w)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/v1/targets/:name/deploy", w.handleDeployTarget)
	deploy := func(query, body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/targets/img/deploy"+query, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("deploy = %d %s", rec.Code, rec.Body.String())
		}
	}
	deploy("", `{"image":"registry.local/app:2.0","actor":"bob"}`)
	deploy("?actor=alice", `{"image":"registry.local/app:bad","actor":"bob"}`)

	rows := historyOf(t, w, "img")
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	bad, good := rows[0], rows[1] // newest first
	if good.Status != BuildStatusSuccess || good.Trigger != triggerImage || good.Actor != "bob" ||
		good.Revision != "sha256:bbbbbbbbbb" || good.ImageRef != "registry.local/app:2.0" || good.Generation != 3 {
		t.Errorf("success row = %+v", good)
	}
	if bad.Status != BuildStatusFailed || bad.Actor != "alice" || bad.ImageRef != "registry.local/app:bad" ||
		!strings.Contains(bad.ErrorSummary, "did not start") || bad.Generation != 4 {
		t.Errorf("failure row = %+v (the query actor wins over the body)", bad)
	}
}

// A rollback is a deploy of its own: trigger "rollback", the actor, the
// version gone back to. A refused one (nothing to go back to) is not.
func TestARollbackIsRecorded(t *testing.T) {
	cases := []struct {
		name       string
		d          *daemonStub
		wantStatus string // "" = no row
	}{
		{"rolls back", rollbackStub("app:bbbbbbb", "app:aaaaaaa", 0), BuildStatusSuccess},
		{"never replaced", rollbackStub("app:aaaaaaa", "", 0), ""},
		{"daemon says nothing to roll back", rollbackStub("app:b", "app:a", http.StatusConflict), ""},
		{"daemon fails", rollbackStub("app:bbbbbbb", "app:aaaaaaa", http.StatusInternalServerError), BuildStatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, tg := lifecycleWatcher(t, tc.d)
			w.db.Model(tg).Update("build_generation", 7)
			call(rollbackRouter(w), http.MethodPost, "/v1/targets/app/rollback?actor=alice")
			rows := historyOf(t, w, "app")
			if tc.wantStatus == "" {
				if len(rows) != 0 {
					t.Fatalf("a refused rollback was recorded: %+v", rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("rows = %+v", rows)
			}
			row := rows[0]
			if row.Status != tc.wantStatus || row.Trigger != triggerRollback || row.Actor != "alice" ||
				row.Revision != "aaaaaaa" || row.ImageRef != "app:aaaaaaa" || row.Generation != 7 {
				t.Errorf("row = %+v", row)
			}
			if got := reload(t, w, tg.ID); got.BuildGeneration != 7 || got.LastBuildStatus != tg.LastBuildStatus {
				t.Errorf("a rollback touched the target: generation=%d status=%q", got.BuildGeneration, got.LastBuildStatus)
			}
		})
	}
}

// Each target keeps its newest deployHistoryKeep rows; another target's rows
// are not counted against it.
func TestHistoryKeepsTheNewestRowsPerTarget(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	a := &Target{Name: "a", ComponentName: "a", RepoURL: "file:///x", Branch: "main"}
	b := &Target{Name: "b", ComponentName: "b", RepoURL: "file:///x", Branch: "main"}
	for _, tg := range []*Target{a, b} {
		if err := w.db.Create(tg).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		w.setBuilding(b, fmt.Sprint("b", i))
		w.recordFailure(b, errors.New("no"))
	}
	for i := 0; i < deployHistoryKeep+5; i++ {
		w.setBuilding(a, fmt.Sprint("rev", i))
		w.recordFailure(a, errors.New("no"))
	}
	rows := historyOf(t, w, "a")
	if len(rows) != deployHistoryKeep {
		t.Fatalf("%d rows kept, want %d", len(rows), deployHistoryKeep)
	}
	if rows[0].Revision != fmt.Sprint("rev", deployHistoryKeep+4) || rows[len(rows)-1].Revision != "rev5" {
		t.Errorf("kept %s..%s, want the newest", rows[0].Revision, rows[len(rows)-1].Revision)
	}
	if got := len(historyOf(t, w, "b")); got != 3 {
		t.Errorf("target b has %d rows, want 3", got)
	}
}

// Deleting a target deletes its history, so a project created later under the
// same name does not inherit it.
func TestDeletingATargetDeletesItsHistory(t *testing.T) {
	w, tg := lifecycleWatcher(t, deployedStub(0))
	other := mkTarget(t, w, "other")
	for _, x := range []*Target{tg, other} {
		w.setBuilding(x, "abc")
		w.recordFailure(x, errors.New("no"))
	}
	if rec := call(lifecycleRouter(w), http.MethodDelete, "/v1/targets/app"); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rows := historyOf(t, w, "app"); len(rows) != 0 {
		t.Errorf("history survived its target: %+v", rows)
	}
	if rows := historyOf(t, w, "other"); len(rows) != 1 {
		t.Errorf("another target's history went too: %+v", rows)
	}
}

func TestDeletingAStackDeletesItsProjectsHistory(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	stack := testStack()
	if err := w.db.Create(stack).Error; err != nil {
		t.Fatal(err)
	}
	project := seedProjectTarget(t, w.db, stack.Name, "api", nil)
	w.setBuilding(project, "abc")
	w.recordFailure(project, errors.New("no"))

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/v1/stacks/:name", w.handleDeleteStack)
	if rec := call(r, http.MethodDelete, "/v1/stacks/"+stack.Name); rec.Code != http.StatusNoContent {
		t.Fatalf("delete stack = %d %s", rec.Code, rec.Body.String())
	}
	if rows := historyOf(t, w, project.Name); len(rows) != 0 {
		t.Errorf("history survived its stack: %+v", rows)
	}
}

func TestListDeploysEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file:///x", Branch: "main"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		w.setBuilding(tg, fmt.Sprint("rev", i))
		w.recordFailure(tg, errors.New("no"))
	}
	r := gin.New()
	r.GET("/v1/targets/:name/deploys", w.handleListDeploys)
	list := func(query string) (int, []DeployRecord) {
		rec := call(r, http.MethodGet, "/v1/targets/web/deploys"+query)
		var out DeployHistoryResponse
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode: %v", err)
			}
		}
		return rec.Code, out.Deploys
	}
	for query, want := range map[string]int{
		"":            deployHistoryDefaultLimit,
		"?limit=5":    5,
		"?limit=500":  30, // clamped to 50; only 30 exist
		"?limit=0":    deployHistoryDefaultLimit,
		"?limit=-3":   deployHistoryDefaultLimit,
		"?limit=many": deployHistoryDefaultLimit,
	} {
		code, got := list(query)
		if code != http.StatusOK || len(got) != want {
			t.Errorf("%q: %d with %d rows, want 200 with %d", query, code, len(got), want)
		}
	}
	_, got := list("?limit=3")
	if got[0].Revision != "rev29" || got[2].Revision != "rev27" || got[0].Target != "web" {
		t.Errorf("not newest first: %+v", got)
	}
	if code := call(r, http.MethodGet, "/v1/targets/nope/deploys").Code; code != http.StatusNotFound {
		t.Errorf("unknown target: %d, want 404", code)
	}
}

func TestClampDeployLimit(t *testing.T) {
	for raw, want := range map[string]int{"": 20, "1": 1, "50": 50, "51": 50, "999999999999999999999": 20, " 7 ": 7} {
		if got := clampDeployLimit(raw); got != want {
			t.Errorf("clampDeployLimit(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestSanitizeActor(t *testing.T) {
	for in, want := range map[string]string{
		"alice":                       "alice",
		"  alice  ":                   "alice",
		"al\x00i\nce\x1b[31m":         "alice[31m",
		"ali\u202ece":                 "alice", // a bidi override is a format character
		"\xffbob":                     "bob",
		"陳小明":                         "陳小明",
		strings.Repeat("a", 100):      strings.Repeat("a", actorMax-1) + "…",
		strings.Repeat("名", actorMax): strings.Repeat("名", actorMax),
		"\t\r\n":                      "",
	} {
		if got := sanitizeActor(in); got != want {
			t.Errorf("sanitizeActor(%q) = %q, want %q", in, got, want)
		}
	}
}

// --- the trigger recorded at every place that sets force_rebuild ---

func pendingOf(t *testing.T, w *Watcher, name string) (force bool, trigger, actor string) {
	t.Helper()
	got, err := getTargetByName(w.db, name)
	if err != nil {
		t.Fatal(err)
	}
	return got.ForceRebuild, got.BuildTrigger, got.BuildActor
}

func TestTriggerForceRecordsForceAndActor(t *testing.T) {
	w, _ := lifecycleWatcher(t, nil)
	r := lifecycleRouter(w)
	r.POST("/v1/targets/:name/trigger", w.handleTriggerTarget)

	call(r, http.MethodPost, "/v1/targets/app/trigger?actor=alice")
	if force, trigger, actor := pendingOf(t, w, "app"); force || trigger != "" || actor != "" {
		t.Errorf("a plain trigger recorded force=%v trigger=%q actor=%q", force, trigger, actor)
	}
	call(r, http.MethodPost, "/v1/targets/app/trigger?force=1&actor=al%07ice")
	if force, trigger, actor := pendingOf(t, w, "app"); !force || trigger != triggerForce || actor != "alice" {
		t.Errorf("force=%v trigger=%q actor=%q", force, trigger, actor)
	}

	// And the sweep's build reads it.
	tg, _ := getTargetByName(w.db, "app")
	w.setBuilding(tg, "abc")
	if tg.attempt.trigger != triggerForce || tg.attempt.actor != "alice" {
		t.Errorf("attempt = %+v", tg.attempt)
	}
}

func TestUploadRecordsUploadAndActor(t *testing.T) {
	w, r := uploadTestWatcher(t)
	createUploadTarget(t, r, "site")
	if rec, _ := putSource(t, r, "site", makeTarGz(t, file("index.html", "v1")), "?actor=alice"); rec.Code != http.StatusAccepted {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	if force, trigger, actor := pendingOf(t, w, "site"); force || trigger != triggerUpload || actor != "alice" {
		t.Errorf("queued upload: force=%v trigger=%q actor=%q", force, trigger, actor)
	}
	tg, _ := getTargetByName(w.db, "site")
	w.setBuilding(tg, tg.UploadRevision)
	if tg.attempt.trigger != triggerUpload || tg.attempt.actor != "alice" {
		t.Errorf("attempt = %+v", tg.attempt)
	}

	if rec, _ := putSource(t, r, "site", makeTarGz(t, file("index.html", "v1")), "?force=1&actor=bob"); rec.Code != http.StatusAccepted {
		t.Fatalf("forced upload: %d %s", rec.Code, rec.Body.String())
	}
	if force, trigger, actor := pendingOf(t, w, "site"); !force || trigger != triggerUpload || actor != "bob" {
		t.Errorf("forced upload: force=%v trigger=%q actor=%q", force, trigger, actor)
	}
}

func TestSetBranchRecordsBranch(t *testing.T) {
	w := giveUpWatcher(t)
	mkTarget(t, w, "app")
	if _, changed, err := w.setTargetBranch("app", "feature"); err != nil || !changed {
		t.Fatalf("set branch: changed=%v err=%v", changed, err)
	}
	if force, trigger, actor := pendingOf(t, w, "app"); !force || trigger != triggerBranch || actor != "" {
		t.Errorf("force=%v trigger=%q actor=%q", force, trigger, actor)
	}
}

func TestSetDomainRecordsDomain(t *testing.T) {
	w := giveUpWatcher(t)
	mkTarget(t, w, "app")
	if _, changed, err := w.setTargetDomain("app", "app.example.com"); err != nil || !changed {
		t.Fatalf("set domain: changed=%v err=%v", changed, err)
	}
	if force, trigger, _ := pendingOf(t, w, "app"); !force || trigger != triggerDomain {
		t.Errorf("force=%v trigger=%q", force, trigger)
	}
}

func TestSetInputsAndManifestRecordTheirTriggers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := giveUpWatcher(t)
	tg := mkTarget(t, w, "app")
	// A pending actor from an earlier request is not carried onto this one.
	w.db.Model(tg).Updates(map[string]any{"build_trigger": triggerForce, "build_actor": "alice", "force_rebuild": true})

	r := gin.New()
	r.PUT("/v1/targets/:name/inputs", w.handleSetInputs)
	r.PUT("/v1/targets/:name/manifest", w.handlePutManifest)
	put := func(path, ct, body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		req.Header.Set("Content-Type", ct)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT %s: %d %s", path, rec.Code, rec.Body.String())
		}
	}

	put("/v1/targets/app/inputs", "application/json", `{"values":{"GREETING":"hi"}}`)
	if force, trigger, actor := pendingOf(t, w, "app"); !force || trigger != triggerInputs || actor != "" {
		t.Errorf("inputs: force=%v trigger=%q actor=%q", force, trigger, actor)
	}

	w.db.Model(tg).Updates(map[string]any{"build_trigger": "", "force_rebuild": false})
	put("/v1/targets/app/manifest", "application/yaml", "version: 1\napp: app\n")
	if force, trigger, _ := pendingOf(t, w, "app"); !force || trigger != triggerManifest {
		t.Errorf("manifest: force=%v trigger=%q", force, trigger)
	}
}

func TestAChangedStackProjectRecordsStack(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	r, err := parseStackManifest([]byte(twoProjectStack))
	if err != nil {
		t.Fatal(err)
	}
	stack := testStack()
	if _, _, err := w.reconcileProjects(stack, r); err != nil {
		t.Fatal(err)
	}
	clearForceRebuild(t, w)

	stack.AuthCredential = "enc:v1:another"
	targets, _, err := w.reconcileProjects(stack, r)
	if err != nil {
		t.Fatal(err)
	}
	p := targets["db-migrate"]
	if !p.ForceRebuild || p.BuildTrigger != triggerStack {
		t.Fatalf("in memory: force=%v trigger=%q", p.ForceRebuild, p.BuildTrigger)
	}
	if force, trigger, _ := pendingOf(t, w, p.Name); !force || trigger != triggerStack {
		t.Errorf("stored: force=%v trigger=%q", force, trigger)
	}
}

// A trigger left over without force_rebuild (a source target) does not
// describe the next build: polling found that revision by itself.
func TestALeftoverTriggerWithoutForceIsPoll(t *testing.T) {
	tg := &Target{BuildTrigger: triggerBranch, BuildActor: "alice"}
	if trigger, actor := pendingTrigger(tg); trigger != triggerPoll || actor != "" {
		t.Errorf("trigger=%q actor=%q", trigger, actor)
	}
	tg.ForceRebuild, tg.BuildTrigger = true, ""
	if trigger, _ := pendingTrigger(tg); trigger != triggerForce {
		t.Errorf("forced without a recorded trigger = %q, want force", trigger)
	}
}

func TestSanitizeText(t *testing.T) {
	for _, tc := range []struct {
		in, want, wantOneLine string
	}{
		{"Fix \x1b[31mred\x1b[0m text", "Fix [31mred[0m text", "Fix [31mred[0m text"},
		{"title\x1b]0;owned\x07 end", "title]0;owned end", "title]0;owned end"},
		{"nul\x00byte", "nulbyte", "nulbyte"},
		{"bad\xff\xfeutf8", "badutf8", "badutf8"},
		{"ali\u202ece \u2066x\u2069", "alice x", "alice x"},
		{"subject\n\n\tbody\r", "subject\n\n\tbody", "subjectbody"},
	} {
		if got := sanitizeText(tc.in, true); got != tc.want {
			t.Errorf("sanitizeText(%q, true) = %q, want %q", tc.in, got, tc.want)
		}
		if got := sanitizeText(tc.in, false); got != tc.wantOneLine {
			t.Errorf("sanitizeText(%q, false) = %q, want %q", tc.in, got, tc.wantOneLine)
		}
	}
}

// A commit's message and author come from the repository and are stored
// sanitized; so is an error summary quoting them.
func TestACommitIsStoredSanitized(t *testing.T) {
	url, branch, _ := newCommitRepo(t, "Fix\x1b[2J it\u202e\x00 now\n\nbody", "al\x1bice\u202e")
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: failingBuilds(t)}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: url, Branch: branch,
		Dockerfile: "Dockerfile", ManifestPath: "-"}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	_ = w.checkAndMaybeBuild(context.Background(), tg)
	row := onlyRow(t, w, "web")
	if row.CommitMessage != "Fix[2J it now\n\nbody" || row.CommitAuthor != "alice" {
		t.Errorf("message=%q author=%q", row.CommitMessage, row.CommitAuthor)
	}

	w.setBuilding(tg, "abc")
	w.recordFailure(tg, errors.New("step \x1b[31mfailed\x00 \xff\u202e here\nsecond line"))
	if got := historyOf(t, w, "web")[0].ErrorSummary; got != "step [31mfailed  here" {
		t.Errorf("error summary = %q", got)
	}
}

// A row that says "building" without a build this process started — one that
// died with an earlier process, or one another watcher runs — is not an
// attempt to record when a later check fails.
func TestAStaleBuildingRowIsNotRecordedOnACheckFailure(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file://" + t.TempDir() + "/missing",
		Branch: "main", LastBuildStatus: BuildStatusBuilding, BuildGeneration: 4}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	fresh, _ := getTargetByName(w.db, "web")
	if err := w.checkAndMaybeBuild(context.Background(), fresh); err == nil {
		t.Fatal("resolving a missing repository was expected to fail")
	}
	if rows := historyOf(t, w, "web"); len(rows) != 0 {
		t.Errorf("a stale building row was recorded as a deploy: %+v", rows)
	}
}

// A panic during this process's build is still recorded, from the re-read row.
func TestAPanicDuringABuildIsRecorded(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop()}
	tg := &Target{Name: "web", ComponentName: "web", RepoURL: "file:///x", Branch: "main",
		ForceRebuild: true, BuildTrigger: triggerDomain}
	if err := w.db.Create(tg).Error; err != nil {
		t.Fatal(err)
	}
	w.recoverTargetPanic("web", func() {
		w.setBuilding(tg, "abc")
		panic("boom")
	})
	row := onlyRow(t, w, "web")
	if row.Status != BuildStatusFailed || row.Trigger != triggerDomain || !strings.Contains(row.ErrorSummary, "panic") {
		t.Errorf("row = %+v", row)
	}
}
