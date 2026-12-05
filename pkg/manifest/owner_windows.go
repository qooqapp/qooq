package manifest

import "io/fs"

// Windows has no uid; checkOwnerOnly does not run there.
func fileOwner(fs.FileInfo) (uint32, bool) { return 0, false }
