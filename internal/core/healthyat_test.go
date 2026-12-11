package core

import (
	"context"
	"testing"
	"time"
)

// HealthyAt is "the probe passed for this run". A database stopped and
// started again kept the old value, and whatever waited for it to be ready
// went ahead before it was.
func TestStopAndStartForgetThatTheComponentWasHealthy(t *testing.T) {
	for _, op := range []string{"stop", "start"} {
		t.Run(op, func(t *testing.T) {
			rt, st := newFakeRuntime(), newFakeStore()
			s := newTestService(rt, st)
			comp := mustDeploy(t, s, "db")
			s.NoteHealthy(context.Background(), comp.ID, comp.Status.ContainerID)
			if got, _ := st.GetComponent(comp.ID); got.Status.HealthyAt.IsZero() {
				t.Fatal("setup: HealthyAt not recorded")
			}

			var err error
			if op == "stop" {
				_, err = s.Stop(context.Background(), comp.ID)
			} else {
				_, err = s.Start(context.Background(), comp.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := st.GetComponent(comp.ID); !got.Status.HealthyAt.Equal(time.Time{}) {
				t.Errorf("HealthyAt = %v after %s, want cleared", got.Status.HealthyAt, op)
			}
		})
	}
}
