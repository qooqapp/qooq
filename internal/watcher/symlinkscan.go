package watcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// errSymlinkEscapes marks a source tree that contains a symlink resolving
// outside it. It is the repo's fault, so it counts toward the give-up limit
// like any other broken build (it is deliberately not notTheRepository).
var errSymlinkEscapes = errors.New("symlink points outside the repo")

// checkSourceSymlinks walks a freshly materialized source tree (a clone, an
// extracted upload, a stack repo) and fails on the first symlink that
// resolves outside root — including a dangling one whose target climbs out
// on its face. Links that stay inside root (node_modules/.bin, a shared
// config directory) are left alone.
//
// This is the one check every entry point that puts repo content on disk
// runs right after doing so. git checks out symlinks exactly as committed
// ("../../etc/x" and "/dev/zero" both survive the clone), and every later step — os.WriteFile of a
// generated file, os.ReadFile of qooq.yaml or package.json — follows them.
// The per-call-site guards (resolveWithin, writeGeneratedDockerfile,
// loadManifest, pkg/manifest's readRepoFile) stay as a second line: this
// scan is the reason a missed call site is not a host file write.
//
// The error names the link by its repo path and its target as committed,
// never the resolved host path.
func checkSourceSymlinks(root string) error {
	roots := []string{filepath.Clean(root)}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != roots[0] {
		roots = append(roots, resolved)
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if err := symlinkStaysWithin(root, roots, rel); err != nil {
			target, _ := os.Readlink(p)
			return fmt.Errorf("%w: %q -> %q (%v)", errSymlinkEscapes, rel, target, err)
		}
		return nil
	})
}

// symlinkStaysWithin walks rel component by component, treating root as
// "/", expanding every symlink met on the way, and reports an error if the
// walk climbs above root or lands on an absolute path outside it. Walking by
// hand (rather than filepath.EvalSymlinks) is what makes a dangling link that
// points outside fail too — the same reasoning as linkStaysWithin (untar.go),
// except that an absolute target that lands inside root is accepted (go-git's
// checkout writes a committed absolute target as is, so in practice such a
// link points at the host; the allowance is for a tree whose absolute links
// were written relative to where it sits).
func symlinkStaysWithin(root string, roots []string, rel string) error {
	hops := 0
	var stack []string
	rest := strings.Split(rel, "/")
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(stack) == 0 {
				return errors.New("resolves above the repo root")
			}
			stack = stack[:len(stack)-1]
			continue
		}
		cur := append(append([]string(nil), stack...), part)
		full := filepath.Join(root, filepath.Join(cur...))
		fi, err := os.Lstat(full)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			stack = cur
			continue
		}
		hops++
		if hops > maxLinkHops {
			return errors.New("too many levels of links")
		}
		target, err := os.Readlink(full)
		if err != nil {
			return fmt.Errorf("read link: %w", err)
		}
		target = filepath.ToSlash(target)
		if filepath.IsAbs(filepath.FromSlash(target)) {
			inside, ok := relativeToRoots(roots, filepath.FromSlash(target))
			if !ok {
				return errors.New("resolves to an absolute path outside the repo")
			}
			stack = nil
			rest = append(strings.Split(inside, "/"), rest...)
			continue
		}
		// The target replaces the link, relative to the link's own directory
		// (stack, which does not include the link's name).
		rest = append(strings.Split(target, "/"), rest...)
	}
	return nil
}

// relativeToRoots returns abs relative to whichever spelling of the root
// contains it (the root as created and its symlink-resolved form — on macOS
// TMPDIR is under /var -> /private/var).
func relativeToRoots(roots []string, abs string) (string, bool) {
	abs = filepath.Clean(abs)
	for _, r := range roots {
		if abs == r {
			return "", true
		}
		if strings.HasPrefix(abs, r+string(os.PathSeparator)) {
			return filepath.ToSlash(strings.TrimPrefix(abs, r+string(os.PathSeparator))), true
		}
	}
	return "", false
}

// generatedDockerfileName is where build.template's output is written, inside
// the build context.
const generatedDockerfileName = "Dockerfile.qooq-generated"

// writeGeneratedDockerfile writes content to contextDir/Dockerfile.qooq-generated
// without ever writing through something the repo put there. A regular file
// of that name is the repo's own and is replaced; anything else (a symlink, a
// directory, a fifo) is refused. The file is then created with O_EXCL, which
// fails rather than follows if a link appears in between.
func writeGeneratedDockerfile(contextDir, content string) error {
	p := filepath.Join(contextDir, generatedDockerfileName)
	if fi, err := os.Lstat(p); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("the repo has a %s that is not a regular file", generatedDockerfileName)
		}
		if err := os.Remove(p); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
