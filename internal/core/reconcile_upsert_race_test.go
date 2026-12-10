package core

import (
	"context"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// An upsert that finishes between a reconcile pass's two snapshots (records,
// then containers) must not have the outgoing container pinned on it. Seen
// for real: the old container, stopped with exit 0 by the upsert, was adopted
// as the component's container; the restart manager "restarted" it, the
// watcher read that as the new version crashing and rolled back, and the
// rollback hit a name conflict with the new container that was running fine.
func TestReconcileDoesNotAdoptTheContainerAnUpsertReplaced(t *testing.T) {
	for _, tc := range []struct {
		name string
		// snapshot is the ContainerID in the pass's record snapshot.
		snapshot string
		// live is what the container listing returns.
		live []runtime.ContainerStatus
	}{
		{"upsert finished after the record snapshot", "old-cid",
			[]runtime.ContainerStatus{{ID: "old-cid", Phase: runtime.PhaseExited}}},
		{"both containers listed, old one last", "new-cid",
			[]runtime.ContainerStatus{{ID: "new-cid", Phase: runtime.PhaseRunning}, {ID: "old-cid", Phase: runtime.PhaseExited}}},
		{"both containers listed, old one first", "new-cid",
			[]runtime.ContainerStatus{{ID: "old-cid", Phase: runtime.PhaseExited}, {ID: "new-cid", Phase: runtime.PhaseRunning}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, st := newFakeRuntime(), newFakeStore()
			svc := newTestService(rt, st)
			c := &Component{ID: "c1", Spec: ComponentSpec{Name: "web", Image: "nginx:2"},
				Status: ComponentStatus{ContainerID: tc.snapshot, Phase: runtime.PhaseRunning, DesiredState: DesiredRunning}}
			if err := st.SaveComponent(c); err != nil {
				t.Fatal(err)
			}
			rt.ListContainersFunc = func(runtime.Filter) ([]runtime.ContainerStatus, error) {
				// The upsert completes here: the record now names the new container.
				fresh, _ := st.GetComponent("c1")
				fresh.Status.ContainerID = "new-cid"
				fresh.Status.Phase = runtime.PhaseRunning
				_ = st.SaveComponent(fresh)
				out := make([]runtime.ContainerStatus, len(tc.live))
				for i, l := range tc.live {
					l.Labels = map[string]string{LabelManaged: "true", LabelComponentID: "c1"}
					out[i] = l
				}
				return out, nil
			}

			if err := svc.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}

			got, _ := st.GetComponent("c1")
			if got.Status.ContainerID != "new-cid" || got.Status.Phase != runtime.PhaseRunning {
				t.Errorf("record = %s/%s, want new-cid/Running", got.Status.ContainerID, got.Status.Phase)
			}
			if n := rt.callCount("CreateContainer") + rt.callCount("RemoveContainer"); n != 0 {
				t.Errorf("restart manager acted on the replaced container (%d create/remove calls)", n)
			}
		})
	}
}
