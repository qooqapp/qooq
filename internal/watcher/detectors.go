package watcher

import (
	"strings"
	"sync"

	"go.uber.org/zap"

	qm "github.com/qooqapp/qooq/pkg/manifest"
)

// configDetectorsDir names the directory of custom project types
// (pkg/manifest/detectors.go). Empty, the default, means none: a watcher
// started by hand behaves exactly as before. `qooq up` points it at
// ~/.qooq/detectors.
//
// It is read from here and nowhere else. Nothing inside a cloned repository is
// ever loaded as a custom type, whatever its name.
const configDetectorsDir = "detectors.dir"

// detectorLoader reloads the directory before each build, so a type someone
// adds or fixes takes effect on the next build without restarting the watcher.
// It is a handful of small files; reading them is noise next to a clone.
type detectorLoader struct {
	dir string
	log *zap.Logger

	mu       sync.Mutex
	lastSeen string // what was reported last time, to say each change once
	reported bool
}

func (l *detectorLoader) reload() {
	if l == nil || l.dir == "" {
		return
	}
	// Load and Use as one step. Workers reload concurrently; without this an
	// older load finishing late could put back types that a newer one had
	// just refused (say, because the directory became writable by others).
	l.mu.Lock()
	defer l.mu.Unlock()
	set, err := qm.LoadDetectors(l.dir)
	var problems []string
	if err != nil {
		// Unreadable, or writable by others: use none rather than the
		// previous set. Building with types the owner can no longer vouch
		// for is the thing the permission check exists to stop.
		problems = append(problems, err.Error())
		set = &qm.DetectorSet{Dir: l.dir}
	} else {
		for _, e := range set.Errors {
			problems = append(problems, e.Error())
		}
	}
	qm.UseDetectors(set)

	names := make([]string, 0, len(set.Detectors))
	for _, d := range set.Detectors {
		names = append(names, d.Name)
	}
	key := strings.Join(names, ",") + "\n" + strings.Join(problems, "\n")
	changed := !l.reported || key != l.lastSeen
	l.lastSeen, l.reported = key, true
	if !changed {
		return
	}
	// A broken type is skipped and the rest load; the watcher keeps
	// deploying. Said at ERROR because a type the owner believes is active
	// and is not will deploy repos the wrong way, quietly.
	for _, p := range problems {
		l.log.Error("custom project type not loaded", zap.String("problem", p))
	}
	l.log.Info("custom project types", zap.String("dir", l.dir), zap.Strings("loaded", names))
}
