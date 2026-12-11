package watcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// The instance id names this watcher installation in targets.claimed_by. It
// used to be minted fresh on every boot, which made a watcher a stranger to
// its own claims: killed mid-build (crash, SIGKILL, OOM, a laptop shut), it
// came back as someone else, and for the rest of the lease its own /deploy and
// uploads got 423 and its stack projects sat held — on a single machine with
// nobody else to wait for. So the id is now created once and kept in a small
// file of the installation's own state, and a restart picks it back up.
//
// The file is held under an exclusive flock for the life of the process. Two
// live processes sharing one id would grant each other every claim, which is
// the race claims exist to stop, and nothing else would notice: two watchers
// started against the same state directory get the persisted id for the
// first and a fresh, unshared one for the second.

// instanceIDFileName sits next to the sqlite file (<sqlite.path>.instance)
// or, with no sqlite file (postgres), in mounts.dir — host-local state of
// this installation either way, which is what makes the id per-installation:
// watchers sharing a postgres keep their own.
const instanceIDFileName = ".watcher-instance"

// instanceIDPath is where this installation keeps its id.
func instanceIDPath() (string, error) {
	if db := viper.GetString("sqlite.path"); db != "" {
		return filepath.Abs(db + ".instance")
	}
	dir := viper.GetString(configMountsDir)
	if dir == "" {
		dir = defaultMountsDir
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(abs, instanceIDFileName), nil
}

// loadInstanceID returns the id stored at path, creating it (0600) on first
// use, and the open, flocked file that keeps a second process from sharing
// it. The caller keeps the file open; closing it (or the process dying, which
// the kernel treats the same) lets the next boot take the id over.
//
// shared reports that another live process holds the file: the returned id
// is then a fresh one that is not persisted.
// errInstanceFileBusy reports that another live process holds the instance file.
var errInstanceFileBusy = errors.New("instance file is held by another process")

func loadInstanceID(path string) (id string, lock *os.File, shared bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", nil, false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", nil, false, err
	}
	if err := lockInstanceFile(f); err != nil {
		f.Close()
		if errors.Is(err, errInstanceFileBusy) {
			return newInstanceID(), nil, true, nil
		}
		return "", nil, false, err
	}
	// Created by an older umask or copied in by hand: still a file only this
	// user should be able to rewrite, since rewriting it is taking over
	// another installation's claims.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return "", nil, false, err
	}
	buf := make([]byte, 256)
	n, err := f.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		f.Close()
		return "", nil, false, err
	}
	if stored := strings.TrimSpace(string(buf[:n])); validInstanceID(stored) {
		return stored, f, false, nil
	}
	// Empty (first boot, or a crash between create and write) or not ours:
	// start over rather than claim under something unreadable.
	id = newInstanceID()
	if err := f.Truncate(0); err != nil {
		f.Close()
		return "", nil, false, err
	}
	if _, err := f.WriteAt([]byte(id+"\n"), 0); err != nil {
		f.Close()
		return "", nil, false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", nil, false, err
	}
	return id, f, false, nil
}

// validInstanceID accepts what newInstanceID produces: printable, one line,
// with the "/" between host and ULID. The bound keeps a stray large file from
// becoming a claimed_by value.
func validInstanceID(s string) bool {
	if s == "" || len(s) > 200 || !strings.Contains(s, "/") {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

// initInstanceID sets m.instanceID for OnStart.
func (m *Watcher) initInstanceID() error {
	path, err := instanceIDPath()
	if err != nil {
		return fmt.Errorf("resolve watcher instance id file: %w", err)
	}
	id, lock, shared, err := loadInstanceID(path)
	if err != nil {
		return fmt.Errorf("watcher instance id file %s: %w", path, err)
	}
	m.instanceID, m.instanceLock = id, lock
	if shared {
		m.log.Warn("another watcher process is using this installation's state; running under a temporary instance id",
			zap.String("file", path), zap.String("instance", id))
	}
	return nil
}
