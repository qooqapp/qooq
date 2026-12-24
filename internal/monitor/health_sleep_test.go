package monitor

import (
	"testing"
	"time"
)

// The incident: one failure before the laptop slept, then failures for as long
// as the docker VM took to answer again after it woke. Neither side of the gap
// counts toward a restart: the count starts over, and failures inside the
// grace period after waking are not counted at all.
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
	// Every failure in the first minute after waking: not counted, so never
	// a restart, however many there are.
	for i := 0; i*10 < int(wakeGrace/time.Second); i++ {
		if got := step(wake.Add(time.Duration(i)*10*time.Second), false); got != outcomeWakeGrace {
			t.Fatalf("failure %ds after waking: %v, want it not counted", i*10, got)
		}
	}
	// Still broken once the host has been awake a while: it reaches the
	// threshold on its own.
	after := wake.Add(wakeGrace)
	for i, want := range []healthOutcome{outcomeFailure, outcomeFailure, outcomeRestart} {
		if got := step(after.Add(time.Duration(i)*10*time.Second), false); got != want {
			t.Fatalf("failure %d after the grace period: %v, want %v", i+1, got, want)
		}
	}
}

// The second half of the incident: a maintenance wake, a few failed probes,
// back to sleep, and again. Each gap starts its own grace period.
func TestRepeatedShortWakesNeverRestart(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second}
	at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	tr.resume(at)
	tr.record(true)
	for wake := 0; wake < 5; wake++ {
		at = at.Add(10 * time.Minute)
		for i := 0; i < 3; i++ {
			tr.resume(at.Add(time.Duration(i) * 10 * time.Second))
			if got := tr.record(false); got == outcomeRestart {
				t.Fatalf("wake %d, failure %d: restarted", wake, i+1)
			}
		}
	}
}

// A success inside the grace period is an ordinary success.
func TestSuccessAfterWakingIsOrdinary(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second}
	t0 := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	tr.resume(t0)
	if got := tr.record(true); got != outcomeFirstPass {
		t.Fatalf("first pass: %v", got)
	}
	tr.resume(t0.Add(time.Hour))
	if got := tr.record(true); got != outcomeOK {
		t.Fatalf("success after waking: %v", got)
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

// A probe slower than the oversleep limit is not a sleep: the gap runs from
// the end of one probe to the start of the next. Measured from the start, every
// probe read as a wake and a broken app was never restarted.
func TestASlowProbeIsNotASleep(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second, timeout: 45 * time.Second}
	at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	step := func(ok bool) healthOutcome {
		tr.resume(at)
		at = at.Add(45 * time.Second) // the probe times out after 45s
		tr.probed(at)
		out := tr.record(ok)
		at = at.Add(10 * time.Second)
		return out
	}
	step(true)
	var got healthOutcome
	for i := 0; i < 3; i++ {
		got = step(false)
	}
	if got != outcomeRestart {
		t.Fatalf("three slow failures: %v, want restart", got)
	}
}

// The incident after v0.8.10: the lid closed while a probe was running, and the
// probe ended on a maintenance wake 38 minutes later. The gap was inside the
// probe, so resume saw none, and three failures in that wake restarted every
// component with a health check.
func TestASleepDuringAProbeIsASleep(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second, timeout: 5 * time.Second}
	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	tr.resume(at)
	tr.probed(at.Add(time.Second))
	tr.record(true) // first pass: restarts armed

	at = at.Add(10 * time.Second)
	tr.resume(at) // the probe starts; the host sleeps during it
	at = at.Add(38 * time.Minute)
	if _, _, woke := tr.probed(at); !woke {
		t.Fatal("a probe that spanned 38 minutes was not taken as a sleep")
	}
	if got := tr.record(false); got != outcomeWakeGrace {
		t.Fatalf("the failure that spanned the sleep: %v, want it not counted", got)
	}
	// The maintenance wake's next probes fail too: still not counted.
	for i := 1; i*10 < int(wakeGrace/time.Second); i++ {
		next := at.Add(time.Duration(i) * 10 * time.Second)
		tr.resume(next)
		tr.probed(next.Add(time.Second))
		if got := tr.record(false); got != outcomeWakeGrace {
			t.Fatalf("failure %ds after waking: %v, want it not counted", i*10, got)
		}
	}
}

// A probe that ends inside its timeout plus the slack is an ordinary probe.
func TestAProbeWithinItsTimeoutIsNoSleep(t *testing.T) {
	tr := &healthTracker{threshold: 3, interval: 10 * time.Second, timeout: 5 * time.Second}
	at := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	tr.resume(at)
	if _, _, woke := tr.probed(at.Add(5*time.Second + probeSleepSlack)); woke {
		t.Fatal("a probe within its timeout and slack was taken as a sleep")
	}
}
