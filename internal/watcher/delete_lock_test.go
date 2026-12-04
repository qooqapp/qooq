package watcher

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Removing a target waits for whoever holds the target (a sweep checking it,
// a build) and does its work under the same lock.
//
// It used to take no lock. A sweep landing between "component removed" and
// "row deleted" saw the component gone, took that for something to heal, and
// deployed it again: the target was removed and its app kept running, owned
// by nothing. Found by an eval run that removed a project seconds after it
// was deployed.
func TestRemovingATargetWaitsForItsLock(t *testing.T) {
	gin.SetMode(gin.TestMode)
	old := deleteLockWait
	deleteLockWait = 300 * time.Millisecond
	t.Cleanup(func() { deleteLockWait = old })

	w := giveUpWatcher(t)
	w.client = (&daemonStub{}).start(t)
	mkTarget(t, w, "app")
	r := gin.New()
	r.DELETE("/v1/targets/:name", w.handleDeleteTarget)
	del := func() int {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/targets/app", nil))
		return rec.Code
	}

	// Held for longer than a removal waits: a build. Refused, and the row stays.
	unlock := w.lockTarget("app")
	if got := del(); got != http.StatusLocked {
		unlock()
		t.Fatalf("removal while a build holds the target = %d, want 423", got)
	}
	if _, err := getTargetByName(w.db, "app"); err != nil {
		unlock()
		t.Fatalf("the refused removal deleted the row anyway: %v", err)
	}

	// Let go while the removal waits: a sweep's check. It goes ahead.
	go func() { time.Sleep(100 * time.Millisecond); unlock() }()
	if got := del(); got != http.StatusNoContent {
		t.Fatalf("removal after the lock was released = %d, want 204", got)
	}
	if _, err := getTargetByName(w.db, "app"); err == nil {
		t.Fatal("the row is still there after a successful removal")
	}
}
