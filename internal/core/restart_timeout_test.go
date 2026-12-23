package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A recreation whose runtime call never answers must give up and release the
// component's lock, rather than hold it for as long as the engine hangs (a
// sleeping docker VM held one for ten hours).
func TestRestartGivesUpOnARuntimeThatDoesNotAnswer(t *testing.T) {
	rt := newFakeRuntime()
	rt.InspectContainerFunc = func(runtime.ContainerID) (runtime.ContainerStatus, error) {
		return runtime.ContainerStatus{}, errors.New("no such container")
	}
	st := newFakeStore()
	s := newTestService(rt, st)
	s.restartTimeout = 50 * time.Millisecond
	comp := mustDeploy(t, s, "web")
	rt.StartBlocksUntilCancel = true

	done := make(chan struct{})
	go func() {
		performRestartNow(t, s, comp.ID, RestartReasonCrash)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("performRestart still blocked on a runtime that never answers")
	}

	// The lock is free again: another operation on the component proceeds.
	locked := make(chan struct{})
	go func() {
		l := s.lockFor(comp.ID)
		l.Lock()
		l.Unlock() //nolint:staticcheck // SA2001: being able to take it is what is tested
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("component lock still held after the recreation gave up")
	}
	if got, _ := st.GetComponent(comp.ID); got.Status.Phase != runtime.PhaseFailed {
		t.Errorf("phase = %s, want Failed after the recreation timed out", got.Status.Phase)
	}
}

// EvaluateRestart inspects the container under the component's lock. An
// engine that never answers must not keep that lock held.
func TestEvaluateRestartGivesUpOnAnInspectThatDoesNotAnswer(t *testing.T) {
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	s.restartInspectTimeout = 50 * time.Millisecond
	comp := mustDeploy(t, s, "web")
	rt.InspectBlocksUntilCancel = true

	done := make(chan struct{})
	go func() {
		s.EvaluateRestart(context.Background(), comp.ID, comp.Status.ContainerID, RestartReasonCrash)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("EvaluateRestart still holds the lock on an Inspect that never answers")
	}
}

// The incident behind this: a health restart while the laptop's docker VM was
// asleep. Removing the old container timed out, the recreation failed, and the
// removal, carried out once the VM woke, killed the container (exit 137) —
// which then read as a crash and restarted it a second time. With the engine
// not answering, the recreation waits and tries again, and the die of its own
// removal does not schedule another restart — even when the host slept
// through the retry, so every stored deadline is already in the past.
func TestRestartWaitsForAnEngineThatDidNotAnswer(t *testing.T) {
	for _, why := range []error{context.DeadlineExceeded, runtime.ErrEngineUnreachable} {
		t.Run(why.Error(), func(t *testing.T) {
			rt := newFakeRuntime()
			st := newFakeStore()
			s := newTestService(rt, st)
			s.restartRetry = 100 * time.Millisecond
			comp := mustDeploy(t, s, "web")
			old := comp.Status.ContainerID

			var mu sync.Mutex
			asleep := true
			rt.RemoveContainerFunc = func(runtime.ContainerID) error {
				mu.Lock()
				defer mu.Unlock()
				if asleep {
					return fmt.Errorf("remove %s: %w", old, why)
				}
				return errors.New("no such container") // carried out meanwhile
			}
			// The container is gone by the time the die arrives; an Inspect
			// that still said Running would end EvaluateRestart early and
			// test nothing.
			rt.InspectContainerFunc = func(runtime.ContainerID) (runtime.ContainerStatus, error) {
				return runtime.ContainerStatus{Phase: runtime.PhaseExited, ExitCode: 137}, nil
			}
			creates := rt.callCount("CreateContainer")
			performRestartNow(t, s, comp.ID, RestartReasonHealth)
			if n := rt.callCount("CreateContainer"); n != creates {
				t.Fatalf("created a container while the engine was not answering (%d creates)", n-creates)
			}

			// The host slept: the wall clock is past every deadline the
			// record holds, while the retry's timer has not fired.
			before, _ := st.GetComponent(comp.ID)
			before.Status.BackoffUntil = time.Now().Add(-time.Hour)
			if err := st.SaveComponent(before); err != nil {
				t.Fatal(err)
			}
			// The VM carries out the removal: the container dies with our
			// own SIGKILL, and the monitor asks for a crash restart.
			s.EvaluateRestart(context.Background(), comp.ID, old, RestartReasonCrash)
			if got, _ := st.GetComponent(comp.ID); got.Status.RestartCount != before.Status.RestartCount {
				t.Errorf("restart count %d -> %d: the die of our own removal counted as a crash",
					before.Status.RestartCount, got.Status.RestartCount)
			}

			mu.Lock()
			asleep = false
			mu.Unlock()
			deadline := time.Now().Add(3 * time.Second)
			for rt.callCount("CreateContainer") == creates {
				if time.Now().After(deadline) {
					t.Fatal("never recreated once the engine answered")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if s.retryPending(comp.ID, old) {
				t.Error("retry still marked pending after the recreation")
			}
		})
	}
}

func TestEngineDidNotAnswer(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("remove x: %w", context.DeadlineExceeded), true},
		{fmt.Errorf("remove x: %w: %w", runtime.ErrEngineUnreachable, errors.New("cannot connect")), true},
		{errors.New("Error response from daemon: No such container: x"), false},
		{context.Canceled, false}, // daemon shutting down
	} {
		if got := engineDidNotAnswer(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestRetryDelayDoublesUpToFiveMinutes(t *testing.T) {
	base := 30 * time.Second
	for attempts, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := retryDelay(base, attempts); got != want {
			t.Errorf("attempt %d: %s, want %s", attempts, got, want)
		}
	}
}

// One retry chain per component. A stale chain (its container replaced since)
// and a fresh schedule that slipped in before the retry was marked must both
// leave the pending retry alone; only its own timer takes it over.
func TestOnlyTheRetrysOwnTimerTakesItOver(t *testing.T) {
	s := newTestService(newFakeRuntime(), newFakeStore())
	stale := s.markRetry("web", "c1", 1)
	current := s.markRetry("web", "c2", 1) // c1 replaced by c2, which hit a sleeping engine too
	if _, ok := s.takeRetry("web", "c1", stale); ok {
		t.Fatal("a stale chain took over the current retry")
	}
	if !s.retryPending("web", "c2") {
		t.Fatal("a stale chain cleared the current retry")
	}
	if _, ok := s.takeRetry("web", "c2", 0); ok {
		t.Fatal("a fresh schedule ran while a retry was pending: two chains")
	}
	if n, ok := s.takeRetry("web", "c2", current); !ok || n != 1 {
		t.Fatalf("own timer: ok=%v attempts=%d", ok, n)
	}
	if _, ok := s.takeRetry("web", "c2", 0); !ok {
		t.Fatal("with nothing pending a fresh schedule must run")
	}
	if _, ok := s.takeRetry("web", "c2", current); ok {
		t.Fatal("a retry whose entry is gone (cancelled) ran")
	}
}

// A manual Start deals with whatever the retry was waiting for, so the next
// crash of the container is a crash again.
func TestStartCancelsAPendingRetry(t *testing.T) {
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	comp := mustDeploy(t, s, "web")
	s.markRetry(comp.ID, comp.Status.ContainerID, 1)
	if _, err := s.Start(context.Background(), comp.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetComponent(comp.ID)
	if s.retryPending(comp.ID, got.Status.ContainerID) {
		t.Error("retry still pending after a manual Start")
	}
}

// Upsert or rollback replaced the container a retry was waiting on. A restart
// of the new container must not be swallowed by the old one's entry.
func TestALeftoverRetryDoesNotBlockTheNewContainer(t *testing.T) {
	s := newTestService(newFakeRuntime(), newFakeStore())
	s.markRetry("web", "c1", 2)
	if n, ok := s.takeRetry("web", "c2", 0); !ok || n != 0 {
		t.Fatalf("fresh restart of the new container: ok=%v attempts=%d", ok, n)
	}
	if s.retryPending("web", "c1") {
		t.Error("the leftover entry is still there")
	}
}

func TestUpsertAndRemoveCancelAPendingRetry(t *testing.T) {
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	comp := mustDeploy(t, s, "web")
	old := comp.Status.ContainerID
	s.markRetry(comp.ID, old, 1)
	spec := comp.Spec
	spec.Image = "web:v2"
	if _, _, err := s.Upsert(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	s.retryMu.Lock()
	_, left := s.retrying[comp.ID]
	s.retryMu.Unlock()
	if left {
		t.Error("retry still pending after an upsert")
	}
	s.markRetry(comp.ID, "whatever", 1)
	if err := s.Remove(context.Background(), comp.ID); err != nil {
		t.Fatal(err)
	}
	s.retryMu.Lock()
	_, left = s.retrying[comp.ID]
	s.retryMu.Unlock()
	if left {
		t.Error("retry still pending after a remove")
	}
}
