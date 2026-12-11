package core

import (
	"context"
	"errors"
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
