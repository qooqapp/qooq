// Package diskwarn is the early warning before a disk fills: one threshold,
// one way to measure, and one message, shared by qooqd (a warning at the top
// of a build's output) and the CLI (`qooq status`), so both say the same thing
// and point to the same cleanup.
//
// It only warns. Nothing here deletes anything: what is safe to remove on a
// machine is the operator's call, and an automatic cleanup that guesses wrong
// removes someone's data. The hard stop is a different mechanism (qooqd's
// -build-min-free-disk, which refuses builds) and is not changed by this one.
package diskwarn

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// DefaultThreshold is the free space below which qooq warns: room for a few
// image builds and their cache, so the warning comes while there is still time
// to act rather than at the build that fails.
const DefaultThreshold uint64 = 5 << 30

// EnvVar sets the threshold for both qooqd and `qooq status` ("0" turns the
// warning off).
const EnvVar = "QOOQ_LOW_DISK_WARN"

// ErrUnsupported is returned by Free on a platform without statfs.
var ErrUnsupported = errors.New("free disk space cannot be measured on this platform")

// ParseSize reads a threshold: a byte count, or a number with a 1024-based
// unit (k, m, g, t, alone or followed by "b" or "ib": 5g, 5GB, 5GiB). Empty
// means the default; "0" means off. Anything else (inf, 1e9, 5ib) is an error
// rather than a guess.
func ParseSize(s string) (uint64, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "" {
		return DefaultThreshold, nil
	}
	bad := fmt.Errorf("not a size (use 5GiB, 512MiB, or a byte count; 0 turns the warning off): %q", s)
	end := 0
	for end < len(v) && (v[end] >= '0' && v[end] <= '9' || v[end] == '.') {
		end++
	}
	num, unit := v[:end], strings.TrimSpace(v[end:])
	mult, ok := sizeUnits[unit]
	if num == "" || !ok {
		return 0, bad
	}
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f*float64(mult) >= math.MaxUint64 {
		return 0, bad
	}
	return uint64(f * float64(mult)), nil
}

var sizeUnits = func() map[string]uint64 {
	m := map[string]uint64{"": 1, "b": 1}
	for i, u := range []string{"k", "m", "g", "t"} {
		mult := uint64(1) << (10 * (i + 1))
		m[u], m[u+"b"], m[u+"ib"] = mult, mult, mult
	}
	return m
}()

// Low reports whether free is below a threshold that is switched on.
func Low(free, threshold uint64) bool { return threshold > 0 && free < threshold }

// Message is the warning, naming the path, what is free, the threshold, and
// what to run. It is one line so it reads as one entry in a log.
func Message(path string, free, threshold uint64) string {
	return fmt.Sprintf("low disk space: %s free on %s (qooq warns below %s, set with %s). "+
		"Free space with `docker system prune` (stopped containers, unused networks, dangling images, build cache) "+
		"and remove images you no longer deploy with `qooq image ls` and `qooq image rm <ref>`. qooq deletes nothing on its own.",
		Human(free), path, Human(threshold), EnvVar)
}

// Human is a byte count in the largest binary unit that fits, to one decimal.
func Human(b uint64) string {
	const k = 1024
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	f := float64(b)
	i := 0
	for f >= k && i < len(units)-1 {
		f /= k
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", b)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}
