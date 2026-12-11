package watcher

import (
	"net/http"
	"testing"
	"time"

	"go.uber.org/zap"
)

// The sweep was the only path that took the cross-process claim. A deploy
// from CI, an upload and a stack's walk acted on a target another watcher
// sharing the database was building at that moment, and both deploys went
// through. Each of them now takes the claim too.

// heldElsewhere gives the named target a live claim owned by another watcher.
func heldElsewhere(t *testing.T, w *Watcher, name string) {
	t.Helper()
	ok, err := claimTarget(w.db, name, "other-host/other-watcher", time.Now())
	if err != nil || !ok {
		t.Fatalf("setup: claim %s for another watcher: ok=%v err=%v", name, ok, err)
	}
}

func TestADeployFromCIWaitsForAnotherWatchersClaim(t *testing.T) {
	d := &imageDaemon{image: "registry.local/app:1.0"}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop(), instanceID: "this-host/this-watcher"}
	tg := imageTarget(t, w)
	heldElsewhere(t, w, tg.Name)

	rec := ciDeploy(t, w, "registry.local/app:2.0")
	if rec.Code != http.StatusLocked {
		t.Fatalf("deploy while another watcher holds the target = %d %s, want 423", rec.Code, rec.Body.String())
	}
	if len(d.upserts) != 0 {
		t.Errorf("deployed anyway: upserts %v", d.upserts)
	}
	if row := reload(t, w, tg.ID); row.BuildGeneration != tg.BuildGeneration || row.ClaimedBy != "other-host/other-watcher" {
		t.Errorf("generation=%d claimed_by=%q, want the row untouched", row.BuildGeneration, row.ClaimedBy)
	}
}

// One watcher on its own: the claim is granted, and given back afterwards so
// the next sweep — here or elsewhere — is not kept waiting out the lease.
func TestADeployFromCIOnOneWatcherReleasesItsClaim(t *testing.T) {
	quickTimeouts(t, time.Second, time.Second, 5*time.Millisecond)
	quickStable(t, 20*time.Millisecond)
	d := &imageDaemon{image: "registry.local/app:1.0"}
	w := &Watcher{db: newTestDB(t), client: d.start(t), log: zap.NewNop(), instanceID: "this-host/this-watcher"}
	tg := imageTarget(t, w)

	if rec := ciDeploy(t, w, "registry.local/app:2.0"); rec.Code != http.StatusOK {
		t.Fatalf("deploy = %d %s", rec.Code, rec.Body.String())
	}
	if row := reload(t, w, tg.ID); row.ClaimedBy != "" {
		t.Errorf("claimed_by = %q after the deploy, want released", row.ClaimedBy)
	}
}

// A claim on a target that does not exist also comes back false; that is
// still a 404, not a 423.
func TestADeployToAMissingTargetIsStillNotFound(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), instanceID: "this-host/this-watcher"}
	if rec := ciDeploy(t, w, "registry.local/app:2.0"); rec.Code != http.StatusNotFound {
		t.Fatalf("deploy to a missing target = %d %s, want 404", rec.Code, rec.Body.String())
	}
}

func TestAnUploadWaitsForAnotherWatchersClaim(t *testing.T) {
	w, r := uploadTestWatcher(t)
	w.instanceID = "this-host/this-watcher"
	createUploadTarget(t, r, "site")
	heldElsewhere(t, w, "site")

	rec, _ := putSource(t, r, "site", makeTarGz(t, file("index.html", "v1")), "")
	if rec.Code != http.StatusLocked {
		t.Fatalf("upload while another watcher holds the target = %d %s, want 423", rec.Code, rec.Body.String())
	}
	if tg, _ := getTargetByName(w.db, "site"); tg.UploadRevision != "" {
		t.Errorf("upload_revision moved to %q under another watcher's build", tg.UploadRevision)
	}
	if got := storedArchives(t, w, "site"); len(got) != 0 {
		t.Errorf("archive stored under another watcher's build: %v", got)
	}

	// The same upload once the other watcher is done goes through.
	if err := releaseTargetClaim(w.db, "site", "other-host/other-watcher"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := putSource(t, r, "site", makeTarGz(t, file("index.html", "v1")), ""); rec.Code != http.StatusAccepted {
		t.Fatalf("upload after release = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAStackLeavesAProjectAnotherWatcherIsBuilding(t *testing.T) {
	w := &Watcher{db: newTestDB(t), log: zap.NewNop(), client: buildAnswering(t, http.StatusInternalServerError),
		instanceID: "this-host/this-watcher"}
	stack := newFailCountStack(t, w)
	url, branch, _ := dockerfileRepo(t)
	api := seedProjectTarget(t, w.db, stack.Name, "api", func(tg *Target) {
		tg.RepoURL, tg.Branch, tg.Dockerfile, tg.ManifestPath = url, branch, "Dockerfile", "-"
	})
	seedProjectTarget(t, w.db, stack.Name, "web", nil)
	heldElsewhere(t, w, api.Name)

	outcomes := runStackPass(t, w, stack)

	if outcomes["api"] != projectHeld || outcomes["web"] != projectSkipped {
		t.Errorf("outcomes = %v, want api held and web skipped", outcomes)
	}
	got := reloadTarget(t, w.db, api.ID)
	if got.BuildGeneration != 0 || got.LastBuildStatus != api.LastBuildStatus {
		t.Errorf("generation=%d status=%q: built a project another watcher holds", got.BuildGeneration, got.LastBuildStatus)
	}
	if got.ClaimedBy != "other-host/other-watcher" {
		t.Errorf("claimed_by = %q, want the other watcher's claim left alone", got.ClaimedBy)
	}
}
