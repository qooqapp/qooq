package watcher

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// bootInstanceID runs the OnStart step that names the watcher, against the
// sqlite path given, and returns the watcher it named.
func bootInstanceID(t *testing.T, w *Watcher, sqlitePath string) {
	t.Helper()
	viper.Set("sqlite.path", sqlitePath)
	t.Cleanup(func() { viper.Set("sqlite.path", "") })
	if err := w.initInstanceID(); err != nil {
		t.Fatalf("initInstanceID: %v", err)
	}
}

// A watcher killed mid-build left its claim on the target. Booted again from
// the same installation it is the same watcher, so a /deploy inside the
// lease goes through instead of answering 423 to its own leftover claim.
// A claim held by a different installation still gets 423.
func TestARestartedWatcherRecognisesItsOwnClaim(t *testing.T) {
	quickTimeouts(t, time.Second, time.Second, 5*time.Millisecond)
	quickStable(t, 20*time.Millisecond)
	dbPath := filepath.Join(t.TempDir(), "watcher.db")
	db := newTestDB(t)

	first := &Watcher{db: db, log: zap.NewNop()}
	bootInstanceID(t, first, dbPath)
	d := &imageDaemon{image: "registry.local/app:1.0"}
	first.client = d.start(t)
	tg := imageTarget(t, first)
	if ok, err := claimTarget(db, tg.Name, first.instanceID, time.Now()); err != nil || !ok {
		t.Fatalf("setup claim: ok=%v err=%v", ok, err)
	}
	first.instanceLock.Close() // the process dies; the kernel drops its flock

	again := &Watcher{db: db, log: zap.NewNop(), client: first.client}
	bootInstanceID(t, again, dbPath)
	t.Cleanup(func() { again.instanceLock.Close() })
	if again.instanceID != first.instanceID {
		t.Errorf("instance id after restart = %q, want %q", again.instanceID, first.instanceID)
	}
	if rec := ciDeploy(t, again, "registry.local/app:2.0"); rec.Code != http.StatusOK {
		t.Fatalf("deploy after restart with its own claim still live = %d %s, want 200", rec.Code, rec.Body.String())
	}

	heldElsewhere(t, again, tg.Name)
	if rec := ciDeploy(t, again, "registry.local/app:3.0"); rec.Code != http.StatusLocked {
		t.Fatalf("deploy while another installation holds the target = %d %s, want 423", rec.Code, rec.Body.String())
	}

	fi, err := os.Stat(dbPath + ".instance")
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("instance id file mode = %v, want 0600", fi.Mode().Perm())
	}
}

// Two live processes on one state directory must not share an id — they
// would grant each other every claim. The second runs under a fresh one, and
// does not overwrite the stored id.
func TestASecondLiveWatcherOnTheSameStateGetsItsOwnID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watcher.db.instance")
	id1, lock1, shared, err := loadInstanceID(path)
	if err != nil || shared {
		t.Fatalf("first: shared=%v err=%v", shared, err)
	}
	defer lock1.Close()
	id2, lock2, shared, err := loadInstanceID(path)
	if err != nil || !shared || lock2 != nil {
		t.Fatalf("second while first is alive: shared=%v lock=%v err=%v", shared, lock2, err)
	}
	if id2 == id1 {
		t.Fatalf("second live process got the first one's id %q", id1)
	}
	lock1.Close()
	id3, lock3, _, err := loadInstanceID(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lock3.Close()
	if id3 != id1 {
		t.Errorf("after the temporary one, stored id = %q, want %q", id3, id1)
	}
}

// Without a sqlite file (postgres) the id lives in mounts.dir, so watchers
// sharing the database still each keep their own.
func TestInstanceIDFileWithoutSqliteIsInMountsDir(t *testing.T) {
	dir := t.TempDir()
	viper.Set("sqlite.path", "")
	viper.Set(configMountsDir, dir)
	t.Cleanup(func() { viper.Set(configMountsDir, "") })
	got, err := instanceIDPath()
	if err != nil || got != filepath.Join(dir, instanceIDFileName) {
		t.Fatalf("instanceIDPath = %q, %v", got, err)
	}
}
