//go:build unix

package diskwarn

import "golang.org/x/sys/unix"

// Free is the space available to an unprivileged writer on the filesystem
// holding path (statfs's f_bavail, not f_bfree: the blocks reserved for root
// are not space a build or a database can use).
func Free(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil //nolint:gosec,unconvert // field types differ per OS
}
