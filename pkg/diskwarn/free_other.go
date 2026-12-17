//go:build !unix

package diskwarn

// Free is not measured here; callers skip the warning.
func Free(string) (uint64, error) { return 0, ErrUnsupported }
