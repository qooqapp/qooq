//go:build unix

package diskwarn

import "golang.org/x/sys/unix"

// Free is the space available to an unprivileged writer on the filesystem
// holding path (statfs's f_bavail, not f_bfree: the blocks reserved for root
// are not space a build or a database can use).
func Free(path string) (uint64, error) {
	free, _, err := Space(path)
	return free, err
}

// Space is Free together with the filesystem's total size. The one statfs
// call in the tree: qooqd's build gate and the low-space warning read the
// same numbers.
func Space(path string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)                                     //nolint:gosec,unconvert // field types differ per OS
	return uint64(st.Bavail) * bs, uint64(st.Blocks) * bs, nil //nolint:gosec,unconvert // field types differ per OS
}
