package manifest

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// maxDetectFileBytes caps every file detection reads (package.json, go.mod,
// go.sum, requirements.txt, a Dockerfile). Detection only looks for a few
// hints; a file bigger than this is not worth reading for them.
const maxDetectFileBytes = 4 << 20

// readRepoFile reads rel under dir for detection, and only when it is a
// regular file that resolves inside dir and is at most maxDetectFileBytes.
//
// Detection runs over directories qooq did not write: a clone of someone
// else's repo on a watcher, or whatever is in the directory `qooq init` was
// pointed at. A committed "package.json -> /etc/passwd" or "go.mod ->
// /dev/zero" must read as "no such file", not as the host file or an endless
// stream. (pkg/ cannot import internal/watcher's resolveWithin; this is the
// same question, asked locally.)
func readRepoFile(dir, rel string) ([]byte, error) {
	if !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%q is not inside the project", rel)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(dir, rel))
	if err != nil {
		return nil, err
	}
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return nil, fmt.Errorf("%q resolves outside the project", rel)
	}
	// Stat before opening: opening a fifo blocks.
	fi, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", rel)
	}
	if fi.Size() > maxDetectFileBytes {
		return nil, errTooLarge(rel)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDetectFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDetectFileBytes {
		return nil, errTooLarge(rel)
	}
	return data, nil
}

func errTooLarge(rel string) error {
	return errors.New(rel + " is too large to read for detection")
}
