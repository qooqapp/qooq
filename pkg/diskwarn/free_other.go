//go:build !unix

package diskwarn

// Free is not measured here; callers skip the warning.
func Free(string) (uint64, error) { return 0, ErrUnsupported }

// Space is not measured here either.
func Space(string) (free, total uint64, err error) { return 0, 0, ErrUnsupported }
