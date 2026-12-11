package watcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/qooqapp/qooq/pkg/tenancy"
)

// Base images are pulled once and then built from cache forever: the docker
// build is not asked to pull its parents, so a FROM nginx:alpine keeps the
// nginx it found the first time even after a security release replaces that
// tag (NGINX2Root, 2026-11-18: the cached alpine tag was 1.31.8 a day after
// 1.31.9 shipped). Pulling on every build would fix that and cost a registry
// round trip per FROM per build — on Docker Hub's anonymous rate limit, with
// many users, that is a way for builds to start failing — and an offline
// machine could not build at all.
//
// So each base is re-pulled at most once per interval, before the build that
// uses it, on the machine that builds. A failed pull is a warning and the
// build goes on with what is cached: a registry blip must not turn into a
// build failure, and a private base the build node cannot pull anonymously
// is still built from whatever it has (as it was before this existed).

const (
	configBaseRefreshInterval  = "build.base_refresh_interval"
	defaultBaseRefreshInterval = 24 * time.Hour
	basePullTimeout            = 5 * time.Minute
)

type baseRefresher struct {
	interval time.Duration
	mu       sync.Mutex
	last     map[string]time.Time // ref -> last attempt, success or not
}

func newBaseRefresher(interval time.Duration) *baseRefresher {
	return &baseRefresher{interval: interval, last: map[string]time.Time{}}
}

// due reports whether ref should be pulled now, and marks it attempted so a
// concurrent build of another project with the same base does not pull it too.
func (b *baseRefresher) due(ref string, now time.Time) bool {
	if b == nil || b.interval <= 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.last[ref]; ok && now.Sub(t) < b.interval {
		return false
	}
	b.last[ref] = now
	return true
}

// refreshBaseImages pulls the stale bases the Dockerfile at path builds FROM.
//
// For a shared-node namespace it first refuses a base whose registry is an
// internal address (dialguard.go), and that fails the build rather than
// skipping the refresh: the build would pull a missing base itself, so a
// skipped refresh would not keep the node from contacting the registry. A
// refusal counts as the repository's failure; a lookup that failed does not
// (checkImageRegistryAllowed marks it).
//
// The classic builder also pulls the image a `COPY --from=<image>` names when
// it is not a stage, so those are checked too — but only checked: they are
// not added to the refresh list, which stays FROM-only as before. (`RUN
// --mount=from=` needs BuildKit; the classic builder refuses any RUN flag.)
// A reference built from ARGs (`ARG BASE=<registry>/x` then `FROM $BASE`) is
// checked after substituting the global ARGs' defaults; one that cannot be
// resolved for certain fails a tenant's build, naming the instruction
// (dockerfileImageRefs). The refresh list itself still skips ARG references.
//
// A Dockerfile this cannot read (a line past the scanner's 1 MiB, say) is
// left to the build to report — except for a tenant, whose images would then
// go unchecked: that fails the build here, saying why.
func (w *Watcher) refreshBaseImages(ctx context.Context, namespace, path string) error {
	tenant := tenancy.IsTenant(namespace)
	refs, _, err := dockerfileRefs(path)
	if err != nil {
		if tenant {
			return unreadableDockerfile(path, err)
		}
		return nil // the build reads the same file and reports the real error
	}
	if tenant {
		all, err := dockerfileImageRefs(path)
		if err != nil {
			return unreadableDockerfile(path, err)
		}
		for _, r := range all {
			name := r.instr + " " + r.ref
			if r.instr != "FROM" {
				name = r.instr + "=" + r.ref
			}
			if !r.resolved {
				return fmt.Errorf("%q: the image this names depends on an ARG qooq cannot resolve before the build "+
					"(use a literal image, or a global ARG with a default before the first FROM, referenced as $NAME or ${NAME})", r.line)
			}
			if err := checkImageRegistryAllowed(ctx, w.allowedRegistries, namespace, r.ref); err != nil {
				if r.line != name && strings.Contains(r.line, "$") {
					return fmt.Errorf("%s (from %q): %w", name, r.line, err)
				}
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	for _, ref := range refs {
		if !w.baseRefresh.due(ref, time.Now()) {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, basePullTimeout)
		err := w.buildNode().PullImageAuth(pctx, ref, "", "")
		cancel()
		if err != nil {
			w.log.Warn("could not refresh base image; building from the cached one",
				zap.String("image", ref), zap.Error(err))
			continue
		}
		w.log.Info("refreshed base image", zap.String("image", ref))
	}
	return nil
}

// unreadableDockerfile is a tenant's build refused because the images its
// Dockerfile names could not be checked. The local path is left out: it is
// the watcher's temp directory, not anything in the tenant's repository.
func unreadableDockerfile(path string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return fmt.Errorf("%s: qooq could not read it to check the images it uses, so the build is refused: %w",
		filepath.Base(path), err)
}

// dockerfileBases lists the external images a Dockerfile builds FROM, in
// order and without repeats. A FROM naming an earlier stage, scratch, or a
// reference built from ARGs is skipped: the first is not an image, the second
// has nothing to pull, and the third cannot be resolved without the build.
func dockerfileBases(path string) ([]string, error) {
	refs, _, err := dockerfileRefs(path)
	return refs, err
}

// dockerfileRefs is dockerfileBases plus the images `COPY --from=` names. A
// --from naming an earlier stage (case-insensitively, as for FROM) or a stage
// index is not an image; one built from ARGs cannot be resolved here.
func dockerfileRefs(path string) (refs, copyFrom []string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	lines, err := dockerfileLogicalLines(f)
	if err != nil {
		return nil, nil, err
	}
	stages := map[string]bool{}
	seen := map[string]bool{}
	seenCopy := map[string]bool{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "COPY") {
			for _, fl := range fields[1:] {
				if !strings.HasPrefix(fl, "--") {
					break
				}
				if len(fl) < 7 || !strings.EqualFold(fl[:7], "--from=") {
					continue
				}
				ref := fl[7:]
				if _, nerr := strconv.Atoi(ref); nerr == nil {
					continue // stage index
				}
				if ref == "" || stages[strings.ToLower(ref)] || strings.Contains(ref, "$") || seenCopy[ref] {
					continue
				}
				seenCopy[ref] = true
				copyFrom = append(copyFrom, ref)
			}
			continue
		}
		if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		args := fields[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		ref := args[0]
		earlierStage := stages[strings.ToLower(ref)]
		if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
			stages[strings.ToLower(args[2])] = true
		}
		if earlierStage || strings.EqualFold(ref, "scratch") || strings.Contains(ref, "$") || seen[ref] {
			continue
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs, copyFrom, nil
}

// dockerfileRef is one image reference a FROM or `COPY --from=` names.
type dockerfileRef struct {
	instr string // "FROM" or "COPY --from"
	// ref is the reference with the global ARGs' defaults substituted;
	// resolved is false when that could not be done for certain.
	ref      string
	resolved bool
	line     string // the whole instruction, for the error message
}

// dockerfileImageRefs lists every image reference a Dockerfile's FROM and
// `COPY --from=` instructions name, including those built from ARGs, for the
// tenant registry check. Stages, stage indexes and scratch are left out.
//
// A FROM may use the ARGs declared before the first FROM; the builder
// substitutes their defaults unless a build-arg overrides them. The watcher
// sends no build-args (pkg/client's BuildImage takes none), so the defaults
// are what the builder uses. An ARG with no default, a name no global ARG
// declares, or any form other than $X and ${X} leaves the reference
// unresolved. Whether the classic builder expands ARGs in `COPY --from=`, and
// from which scope (global or the stage's own ARGs), is not something this
// code can rely on, so any $ there leaves it unresolved too.
func dockerfileImageRefs(path string) ([]dockerfileRef, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines, err := dockerfileLogicalLines(f)
	if err != nil {
		return nil, err
	}
	globalArgs := map[string]*string{} // nil: declared without a usable default
	sawFrom := false
	stages := map[string]bool{}
	var out []dockerfileRef
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch {
		case strings.EqualFold(fields[0], "ARG") && !sawFrom:
			for _, decl := range fields[1:] {
				name, val, hasDefault := strings.Cut(decl, "=")
				if !hasDefault {
					if _, ok := globalArgs[name]; !ok {
						globalArgs[name] = nil
					}
					continue
				}
				if exp, ok := expandGlobalArgs(unquoteArg(val), globalArgs); ok {
					globalArgs[name] = &exp
				} else {
					globalArgs[name] = nil
				}
			}
		case strings.EqualFold(fields[0], "COPY") && len(fields) >= 2:
			for _, fl := range fields[1:] {
				if !strings.HasPrefix(fl, "--") {
					break
				}
				if len(fl) < 7 || !strings.EqualFold(fl[:7], "--from=") {
					continue
				}
				ref := fl[7:]
				if _, nerr := strconv.Atoi(ref); nerr == nil {
					continue // stage index
				}
				if ref == "" || stages[strings.ToLower(ref)] {
					continue
				}
				out = append(out, dockerfileRef{instr: "COPY --from", ref: ref,
					resolved: !strings.Contains(ref, "$"), line: line})
			}
		case strings.EqualFold(fields[0], "FROM") && len(fields) >= 2:
			sawFrom = true
			args := fields[1:]
			for len(args) > 0 && strings.HasPrefix(args[0], "--") {
				args = args[1:]
			}
			if len(args) == 0 {
				continue
			}
			ref, resolved := expandGlobalArgs(args[0], globalArgs)
			if !resolved {
				ref = args[0]
			}
			earlierStage := stages[strings.ToLower(args[0])] || (resolved && stages[strings.ToLower(ref)])
			if len(args) >= 3 && strings.EqualFold(args[1], "AS") {
				stages[strings.ToLower(args[2])] = true
			}
			if earlierStage || (resolved && strings.EqualFold(ref, "scratch")) {
				continue
			}
			out = append(out, dockerfileRef{instr: "FROM", ref: ref, resolved: resolved, line: line})
		}
	}
	return out, nil
}

// unquoteArg strips one pair of matching quotes from an ARG default.
func unquoteArg(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// expandGlobalArgs substitutes $NAME and ${NAME} from args. It reports false
// when a name is undeclared or has no default, or when the string uses any
// other form ($ followed by anything else, ${X:-y}, a backslash escape):
// those are where the builder could resolve something other than what this
// code would guess.
func expandGlobalArgs(s string, args map[string]*string) (string, bool) {
	if !strings.Contains(s, "$") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '\\':
			return "", false
		case '$':
		default:
			b.WriteByte(s[i])
			i++
			continue
		}
		i++
		var name string
		if i < len(s) && s[i] == '{' {
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return "", false
			}
			name = s[i+1 : i+end]
			i += end + 1
		} else {
			j := i
			for j < len(s) && isArgNameByte(s[j], j > i) {
				j++
			}
			name = s[i:j]
			i = j
		}
		if !validArgName(name) {
			return "", false
		}
		v, ok := args[name]
		if !ok || v == nil {
			return "", false
		}
		b.WriteString(*v)
	}
	return b.String(), true
}

func isArgNameByte(c byte, notFirst bool) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (notFirst && c >= '0' && c <= '9')
}

func validArgName(n string) bool {
	if n == "" {
		return false
	}
	for i := 0; i < len(n); i++ {
		if !isArgNameByte(n[i], i > 0) {
			return false
		}
	}
	return true
}

// directiveRe is a Dockerfile parser directive (`# escape=“), as the
// Dockerfile parser matches it.
var directiveRe = regexp.MustCompile(`^#\s*([a-zA-Z][a-zA-Z0-9]*)\s*=\s*(.+?)\s*$`)

// dockerfileLogicalLines joins a Dockerfile's physical lines into the
// instructions the builder sees, the way its parser does: a line ending in
// the escape character (`\`, or what a leading `# escape=` directive names)
// continues on the next one, with the escape and any blanks after it removed
// and nothing inserted; full-line comments and empty lines inside a
// continuation are skipped. Read line by line instead, `FROM \` and an
// image on the next line was a FROM with no image — and an image nobody
// checked.
func dockerfileLogicalLines(r io.Reader) ([]string, error) {
	escape := byte('\\')
	directives := true
	var lines []string
	var cur strings.Builder
	continuing := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for sc.Scan() {
		raw := strings.TrimRight(sc.Text(), "\r\n")
		if first {
			raw = strings.TrimPrefix(raw, "\ufeff")
			first = false
		}
		trimmed := strings.TrimLeft(raw, " \t")
		if directives {
			if m := directiveRe.FindStringSubmatch(trimmed); m != nil {
				if strings.EqualFold(m[1], "escape") && (m[2] == "`" || m[2] == "\\") {
					escape = m[2][0]
				}
				continue
			}
			directives = false
		}
		if strings.HasPrefix(trimmed, "#") || strings.TrimSpace(trimmed) == "" {
			continue // a comment or empty line, inside a continuation or not
		}
		line := raw
		if !continuing {
			line = trimmed
		}
		body := strings.TrimRight(line, " \t")
		continuing = strings.HasSuffix(body, string(escape))
		if continuing {
			line = body[:len(body)-1]
		}
		cur.WriteString(line)
		if !continuing {
			lines = append(lines, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}
	return lines, sc.Err()
}
