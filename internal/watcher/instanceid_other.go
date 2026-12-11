//go:build !unix

package watcher

import "os"

// lockInstanceFile is a no-op where flock is not available: the id is still
// kept across restarts, but two processes sharing one state directory are
// not told apart. Releases only target unix systems.
func lockInstanceFile(*os.File) error { return nil }
