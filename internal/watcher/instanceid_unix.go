//go:build unix

package watcher

import (
	"errors"
	"os"
	"syscall"
)

// lockInstanceFile takes an exclusive, non-blocking lock on f for the life of
// the process; errInstanceFileBusy means another live process holds it.
func lockInstanceFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errInstanceFileBusy
	}
	return err
}
