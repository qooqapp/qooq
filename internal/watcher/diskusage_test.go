package watcher

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One total per namespace directory, links not followed: a link to a big file
// elsewhere must not count, or one user could make another's usage anything.
func TestMountsAreMeasuredPerNamespace(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o644)
	}
	write("acme--prod/api-db/data/base", 3000)
	write("acme--prod/api/files/conf", 500)
	write("bob--prod/web-db/data/x", 7)
	outside := filepath.Join(t.TempDir(), "huge")
	os.WriteFile(outside, bytes.Repeat([]byte("y"), 1<<20), 0o644)
	os.Symlink(outside, filepath.Join(root, "bob--prod", "link"))

	got, byComp, err := measureMounts(root)
	if err != nil {
		t.Fatal(err)
	}
	if got["acme--prod"] != 3500 || got["bob--prod"] != 7 {
		t.Errorf("measured %v, want acme--prod 3500 and bob--prod 7", got)
	}
	if byComp["acme--prod/api-db"] != 3000 || byComp["acme--prod/api"] != 500 || byComp["bob--prod/web-db"] != 7 {
		t.Errorf("per component %v, want api-db 3000, api 500, web-db 7", byComp)
	}
	if _, ok := byComp["bob--prod/link"]; ok {
		t.Errorf("the link was counted as a component: %v", byComp)
	}

	if m, _, err := measureMounts(filepath.Join(root, "missing")); err != nil || len(m) != 0 {
		t.Errorf("a missing mounts dir: %v, %v", m, err)
	}
}

// A held target is not built by polling and not by a forced deploy either;
// trigger and upload refuse instead of accepting work that would never run.
func TestAQuotaHoldStopsEveryWayOfDeploying(t *testing.T) {
	w := giveUpWatcher(t)
	tg := mkTarget(t, w, "app")
	w.db.Model(tg).Updates(map[string]any{"quota_hold": "over the 5 GB data limit", "force_rebuild": true})

	due, err := dueTargets(w.db, time.Now().Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range due {
		if d.Name == "app" {
			t.Error("a held target is still due, even forced")
		}
	}

	r := lifecycleRouter(w)
	r.POST("/v1/targets/:name/trigger", w.handleTriggerTarget)
	r.PUT("/v1/targets/:name/quota-hold", w.handleQuotaHold)
	if rec := call(r, http.MethodPost, "/v1/targets/app/trigger?force=1"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "5 GB") {
		t.Errorf("trigger on a held target: %d %s", rec.Code, rec.Body.String())
	}

	// Released: due again.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/v1/targets/app/quota-hold", strings.NewReader(`{"reason":""}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("release: %d %s", rec.Code, rec.Body.String())
	}
	due, _ = dueTargets(w.db, time.Now().Add(time.Hour), "")
	found := false
	for _, d := range due {
		found = found || d.Name == "app"
	}
	if !found {
		t.Error("a released target is still not due")
	}
}

// Data moved to the trash is still on the disk: it counts toward the namespace
// it came from, and is not reported as a namespace of its own.
func TestTrashedDataCountsTowardItsNamespace(t *testing.T) {
	root := t.TempDir()
	write := func(rel string, n int) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o644)
	}
	write("acme--prod/api/files/conf", 100)
	write(trashDirName+"/acme--prod/old-db.20260101T000000.000000000Z/data/base", 4000)
	write(trashDirName+"/gone--ns/db.20260101T000000.000000000Z/data/base", 50)

	byNS, _, err := measureMounts(root)
	if err != nil {
		t.Fatal(err)
	}
	if byNS["acme--prod"] != 4100 {
		t.Errorf("acme--prod = %d, want 4100 (live data plus trash)", byNS["acme--prod"])
	}
	if byNS["gone--ns"] != 50 {
		t.Errorf("gone--ns = %d, want 50 (only trash left)", byNS["gone--ns"])
	}
	if _, ok := byNS[trashDirName]; ok {
		t.Errorf("the trash was reported as a namespace: %v", byNS)
	}
}

// A pass over the trash removes what it can and leaves the live tree alone.
func TestEmptyTrashRemovesTrashedDataOnly(t *testing.T) {
	root := t.TempDir()
	write := func(rel string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	write("acme--prod/api/files/conf")
	write(trashDirName + "/acme--prod/old-db.1/data/base")
	write(trashDirName + "/acme--prod/old-db.2/data/base")

	if n := emptyTrash(root); n != 2 {
		t.Errorf("removed = %d, want 2", n)
	}
	if _, err := os.Stat(filepath.Join(root, trashDirName, "acme--prod", "old-db.1")); !os.IsNotExist(err) {
		t.Errorf("trashed data survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "acme--prod", "api", "files", "conf")); err != nil {
		t.Errorf("live data was touched: %v", err)
	}
	if n := emptyTrash(filepath.Join(root, "missing")); n != 0 {
		t.Errorf("missing dir: removed = %d", n)
	}
}

// The namespace directory survives a pass: trashComponentData creates it and
// then renames into it, and deleting it in between would strand the data.
func TestEmptyTrashKeepsTheNamespaceDirectory(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, trashDirName, "acme--prod", "old-db.1", "f")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyTrash(root)
	if fi, err := os.Stat(filepath.Join(root, trashDirName, "acme--prod")); err != nil || !fi.IsDir() {
		t.Fatalf("namespace directory was removed: %v", err)
	}
}

// A .trash that is a link is not followed: the deletes would land wherever it
// points.
func TestEmptyTrashDoesNotFollowALinkedTrash(t *testing.T) {
	root, elsewhere := t.TempDir(), t.TempDir()
	victim := filepath.Join(elsewhere, "acme--prod", "keep", "f")
	if err := os.MkdirAll(filepath.Dir(victim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, trashDirName)); err != nil {
		t.Skip("symlinks not available:", err)
	}
	if n := emptyTrash(root); n != 0 {
		t.Errorf("removed = %d through a linked .trash", n)
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("data behind the link was deleted: %v", err)
	}
}
