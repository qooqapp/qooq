package monitor

import (
	"testing"
	"time"
)

// The incident: one failure before the laptop slept, two in the seconds after
// it woke (the docker VM's network not back yet) — three "consecutive"
// failures and a restart of a working app. A gap starts the count over.
func TestFailuresAcrossASleepDoNotAddUp(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second}
	t0 := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	step := func(at time.Time, ok bool) healthOutcome {
		tr.resume(at)
		return tr.record(ok)
	}

	step(t0, true) // first pass: restarts armed
	if got := step(t0.Add(10*time.Second), false); got != outcomeFailure {
		t.Fatalf("failure before sleep: %v", got)
	}
	wake := t0.Add(8 * time.Hour)
	if got := step(wake, false); got != outcomeFailure {
		t.Fatalf("first failure after waking: %v, want a plain failure", got)
	}
	if got := step(wake.Add(10*time.Second), false); got != outcomeFailure {
		t.Fatalf("second failure after waking restarted: %v (the failure before the sleep was counted)", got)
	}
	// Still broken after waking: it reaches the threshold on its own.
	if got := step(wake.Add(20*time.Second), false); got != outcomeRestart {
		t.Fatalf("third failure after waking: %v, want restart", got)
	}
}

func TestOnTimeProbesStillCountConsecutively(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second}
	t0 := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	tr.resume(t0)
	tr.record(true)
	var got healthOutcome
	for i := 1; i <= 3; i++ {
		// A late tick (a slow probe, a busy host) is not a sleep.
		tr.resume(t0.Add(time.Duration(i) * 25 * time.Second))
		got = tr.record(false)
	}
	if got != outcomeRestart {
		t.Fatalf("three failures 25s apart with a 10s interval: %v, want restart", got)
	}
}
