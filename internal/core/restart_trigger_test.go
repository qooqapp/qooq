package core

import (
	"context"
	"testing"
	"time"

	"github.com/qooqapp/qooq/internal/runtime"
)

// evaluateRestartNow triggers the restart manager about the container the
// record currently names — what the monitor and reconcile do when nothing
// has replaced it in between.
func evaluateRestartNow(t *testing.T, s *Service, id, reason string) {
	t.Helper()
	comp, err := s.store.GetComponent(id)
	if err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	s.EvaluateRestart(context.Background(), id, comp.Status.ContainerID, reason)
}

// performRestartNow runs the restart timer's callback for the container the
// record currently names, arming BackoffUntil first as EvaluateRestart would
// have when it scheduled the timer.
func performRestartNow(t *testing.T, s *Service, id, reason string) {
	t.Helper()
	comp, err := s.store.GetComponent(id)
	if err != nil {
		t.Fatalf("load %s: %v", id, err)
	}
	if comp.Status.BackoffUntil.IsZero() {
		comp.Status.BackoffUntil = time.Now()
		if err := s.store.SaveComponent(comp); err != nil {
			t.Fatal(err)
		}
	}
	s.performRestart(context.Background(), id, comp.Status.ContainerID, reason)
}

// The health checker of an outgoing container keeps probing while an upsert
// holds the component's lock; its restart trigger then waits on that lock.
// When it gets in, the record already names the new container. Restarting
// then hit the new version, and the watcher, seeing RestartCount=1 inside its
// verification window, rolled the new version back.
func TestRestartTriggerForAReplacedContainerIsIgnored(t *testing.T) {
	for _, reason := range []string{RestartReasonHealth, RestartReasonCrash, RestartReasonDrift} {
		t.Run(reason, func(t *testing.T) {
			rt := newFakeRuntime()
			rt.InspectContainerFunc = func(id runtime.ContainerID) (runtime.ContainerStatus, error) {
				return runtime.ContainerStatus{ID: id, Phase: runtime.PhaseExited}, nil
			}
			st := newFakeStore()
			s := newTestService(rt, st)
			comp := mustDeploy(t, s, "web")
			old := comp.Status.ContainerID

			// The upsert holds the lock; the trigger about the old container
			// queues behind it.
			lock := s.lockFor(comp.ID)
			lock.Lock()
			done := make(chan struct{})
			go func() {
				s.EvaluateRestart(context.Background(), comp.ID, old, reason)
				close(done)
			}()
			time.Sleep(20 * time.Millisecond)
			cur, _ := st.GetComponent(comp.ID)
			cur.Status.ContainerID = "replacement"
			cur.Status.RestartCount = 0
			cur.Status.BackoffUntil = time.Time{}
			if err := st.SaveComponent(cur); err != nil {
				t.Fatal(err)
			}
			lock.Unlock()
			<-done

			got, _ := st.GetComponent(comp.ID)
			if got.Status.RestartCount != 0 || !got.Status.BackoffUntil.IsZero() {
				t.Errorf("restart scheduled for the new container (restart_count=%d, backoff_until=%v); the trigger was about %s",
					got.Status.RestartCount, got.Status.BackoffUntil, old)
			}
		})
	}
}

// A restart scheduled for one container must not recreate the one an upsert
// put in its place before the timer fired.
func TestScheduledRestartForAReplacedContainerIsDropped(t *testing.T) {
	rt := newFakeRuntime()
	rt.InspectContainerFunc = func(id runtime.ContainerID) (runtime.ContainerStatus, error) {
		return runtime.ContainerStatus{ID: id, Phase: runtime.PhaseExited}, nil
	}
	st := newFakeStore()
	s := newTestService(rt, st)
	comp := mustDeploy(t, s, "web")
	old := comp.Status.ContainerID

	cur, _ := st.GetComponent(comp.ID)
	cur.Status.ContainerID = "replacement"
	cur.Status.BackoffUntil = time.Now() // a schedule is pending
	if err := st.SaveComponent(cur); err != nil {
		t.Fatal(err)
	}
	creates := rt.callCount("CreateContainer")

	s.performRestart(context.Background(), comp.ID, old, RestartReasonHealth)

	if rt.callCount("RemoveContainer") != 0 || rt.callCount("CreateContainer") != creates {
		t.Errorf("the replacement was recreated by a restart scheduled for %s", old)
	}
}

// A manual Start after a crash clears the pending backoff; the timer that
// fires afterwards is about a crash that has been dealt with.
func TestScheduledRestartAfterAManualStartIsDropped(t *testing.T) {
	rt := newFakeRuntime()
	rt.InspectContainerFunc = func(id runtime.ContainerID) (runtime.ContainerStatus, error) {
		return runtime.ContainerStatus{ID: id, Phase: runtime.PhaseExited}, nil
	}
	st := newFakeStore()
	s := newTestService(rt, st)
	comp := mustDeploy(t, s, "web")

	s.EvaluateRestart(context.Background(), comp.ID, comp.Status.ContainerID, RestartReasonCrash)
	if got, _ := st.GetComponent(comp.ID); got.Status.BackoffUntil.IsZero() {
		t.Fatal("no restart scheduled")
	}
	if _, err := s.Start(context.Background(), comp.ID); err != nil {
		t.Fatal(err)
	}
	creates := rt.callCount("CreateContainer")

	s.performRestart(context.Background(), comp.ID, comp.Status.ContainerID, RestartReasonCrash)

	if rt.callCount("CreateContainer") != creates {
		t.Error("a restart whose backoff a manual Start cleared still recreated the container")
	}
}

// Start and OOM events about a container the record no longer names must not
// be applied to its replacement: a late "start" would mark a replacement that
// has not started Running, and a late "oom" would pin the old container's
// OOM on the new one as its LastError.
func TestHandleEventIgnoresStartAndOOMOfAReplacedContainer(t *testing.T) {
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	comp := mustDeploy(t, s, "web")
	old := runtime.ContainerID(comp.Status.ContainerID)

	cur, _ := st.GetComponent(comp.ID)
	cur.Status.ContainerID = "replacement"
	cur.Status.Phase = runtime.PhaseCreating
	cur.Status.StartedAt = time.Time{}
	cur.Status.LastError = ""
	if err := st.SaveComponent(cur); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{LabelComponentID: comp.ID}

	s.HandleEvent(context.Background(), runtime.Event{ContainerID: old, Action: "start", Labels: labels})
	s.HandleEvent(context.Background(), runtime.Event{ContainerID: old, Action: "oom", Labels: labels})

	got, _ := st.GetComponent(comp.ID)
	if got.Status.Phase != runtime.PhaseCreating || !got.Status.StartedAt.IsZero() {
		t.Errorf("old container's start applied to the replacement: phase=%s started_at=%v", got.Status.Phase, got.Status.StartedAt)
	}
	if got.Status.LastError != "" {
		t.Errorf("old container's OOM pinned on the replacement: LastError=%q", got.Status.LastError)
	}

	// The current container's own events still apply.
	s.HandleEvent(context.Background(), runtime.Event{ContainerID: "replacement", Action: "start", Labels: labels})
	if got, _ := st.GetComponent(comp.ID); got.Status.Phase != runtime.PhaseRunning {
		t.Errorf("current container's start not applied: phase=%s", got.Status.Phase)
	}
}
