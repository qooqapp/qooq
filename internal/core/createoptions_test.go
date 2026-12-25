package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/qooqapp/qooq/internal/runtime"
)

// Recreating a component that had a history elsewhere: the previous image is
// what the first rollback goes back to, on both create paths.
func TestCreateOptions_PreviousImageSeededOnCreate(t *testing.T) {
	for _, path := range []string{"deploy", "upsert"} {
		t.Run(path, func(t *testing.T) {
			rt := newFakeRuntime()
			st := newFakeStore()
			s := newTestService(rt, st)
			spec := ComponentSpec{Name: "api", Image: "api:v2"}
			opts := CreateOptions{PreviousImage: "api:v1"}

			var comp *Component
			var err error
			if path == "deploy" {
				comp, err = s.DeployWith(context.Background(), spec, opts)
			} else {
				var created bool
				comp, created, err = s.UpsertWith(context.Background(), spec, opts)
				if err == nil && !created {
					t.Fatal("upsert of a new name did not create")
				}
			}
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			stored, _ := st.GetComponent(comp.ID)
			if stored.Status.PreviousImage != "api:v1" {
				t.Fatalf("PreviousImage = %q, want api:v1", stored.Status.PreviousImage)
			}
			if stored.Status.DesiredState != DesiredRunning || stored.Status.Phase != runtime.PhaseRunning {
				t.Fatalf("state = %s/%s, want Running/Running", stored.Status.DesiredState, stored.Status.Phase)
			}

			// The point of seeding it: rollback works on the new machine.
			rolled, err := s.Rollback(context.Background(), comp.ID)
			if err != nil {
				t.Fatalf("Rollback: %v", err)
			}
			if rolled.Spec.Image != "api:v1" || rolled.Status.PreviousImage != "api:v2" {
				t.Fatalf("after rollback image=%s previous=%s, want api:v1/api:v2", rolled.Spec.Image, rolled.Status.PreviousImage)
			}
		})
	}
}

// Stopped creates the container and never starts it, on both create paths.
func TestCreateOptions_StoppedNeverStarts(t *testing.T) {
	for _, path := range []string{"deploy", "upsert"} {
		t.Run(path, func(t *testing.T) {
			rt := newFakeRuntime()
			st := newFakeStore()
			s := newTestService(rt, st)
			spec := ComponentSpec{Name: "db", Image: "postgres:16"}
			opts := CreateOptions{Stopped: true}

			var comp *Component
			var err error
			if path == "deploy" {
				comp, err = s.DeployWith(context.Background(), spec, opts)
			} else {
				comp, _, err = s.UpsertWith(context.Background(), spec, opts)
			}
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if n := rt.callCount("StartContainer"); n != 0 {
				t.Fatalf("StartContainer called %d times, want 0", n)
			}
			if n := rt.callCount("CreateContainer"); n != 1 {
				t.Fatalf("CreateContainer called %d times, want 1", n)
			}
			stored, _ := st.GetComponent(comp.ID)
			if stored.Status.DesiredState != DesiredStopped || stored.Status.Phase != runtime.PhaseExited {
				t.Fatalf("state = %s/%s, want Stopped/Exited", stored.Status.DesiredState, stored.Status.Phase)
			}
			if stored.Status.ContainerID == "" {
				t.Fatal("no container recorded: a later Start would have nothing to start")
			}

			// Reconcile sees docker's "created" container: it must stay
			// stopped and not read as a deploy in progress, and nothing may
			// start it.
			rt.ListContainersFunc = func(runtime.Filter) ([]runtime.ContainerStatus, error) {
				return []runtime.ContainerStatus{{
					ID: runtime.ContainerID(stored.Status.ContainerID), Phase: runtime.PhaseCreating,
					Labels: map[string]string{LabelManaged: "true", LabelComponentID: comp.ID},
				}}, nil
			}
			if err := s.Reconcile(context.Background()); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			after, _ := st.GetComponent(comp.ID)
			if after.Status.Phase != runtime.PhaseExited {
				t.Fatalf("after reconcile phase = %s, want Exited", after.Status.Phase)
			}
			if n := rt.callCount("StartContainer"); n != 0 {
				t.Fatalf("reconcile started a stopped component (%d starts)", n)
			}

			// A manual start runs the container that was created.
			if _, err := s.Start(context.Background(), comp.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if n := rt.callCount("StartContainer"); n != 1 {
				t.Fatalf("StartContainer called %d times after Start, want 1", n)
			}
		})
	}
}

// On the replace path the options are refused, and the existing component is
// left exactly as it was.
func TestCreateOptions_RefusedOnReplace(t *testing.T) {
	for name, opts := range map[string]CreateOptions{
		"previous_image": {PreviousImage: "api:v0"},
		"stopped":        {Stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			rt := newFakeRuntime()
			st := newFakeStore()
			s := newTestService(rt, st)
			orig := mustDeploy(t, s, "api")
			before := rt.callCount("CreateContainer")

			_, _, err := s.UpsertWith(context.Background(), ComponentSpec{Name: "api", Image: "img:v2"}, opts)
			if !errors.Is(err, ErrCreateOnlyOption) {
				t.Fatalf("err = %v, want ErrCreateOnlyOption", err)
			}
			if rt.callCount("CreateContainer") != before || rt.callCount("StopContainer") != 0 || rt.callCount("RemoveContainer") != 0 {
				t.Fatal("refused upsert touched the container")
			}
			stored, _ := st.GetComponent(orig.ID)
			if stored.Spec.Image != "img:latest" || stored.Status.PreviousImage != "" {
				t.Fatalf("refused upsert changed the record: image=%s previous=%s", stored.Spec.Image, stored.Status.PreviousImage)
			}
		})
	}
}

// Deploy only ever creates: a taken name is the usual conflict, options or not.
func TestCreateOptions_DeployNameConflict(t *testing.T) {
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	mustDeploy(t, s, "api")
	_, err := s.DeployWith(context.Background(), ComponentSpec{Name: "api", Image: "img:v2"}, CreateOptions{PreviousImage: "x"})
	if !errors.Is(err, ErrNameConflict) {
		t.Fatalf("err = %v, want ErrNameConflict", err)
	}
}

// A seeded advertise host is what the component records, on both create paths,
// and a later Start keeps it — so a component whose env names the source
// machine is reported stale here.
func TestCreateOptions_AdvertiseHostSeeded(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%v", stopped), func(t *testing.T) {
			rt := newFakeRuntime()
			st := newFakeStore()
			s := newTestService(rt, st)
			s.SetAdvertiseHost(func() string { return "10.0.0.2" })
			comp, err := s.DeployWith(context.Background(), ComponentSpec{Name: "api", Image: "img:v1"},
				CreateOptions{AdvertiseHost: "10.0.0.1", Stopped: stopped})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := st.GetComponent(comp.ID); got.Status.AdvertiseHost != "10.0.0.1" {
				t.Fatalf("AdvertiseHost = %q, want the seeded 10.0.0.1", got.Status.AdvertiseHost)
			}
			if stopped {
				if _, err := s.Start(context.Background(), comp.ID); err != nil {
					t.Fatal(err)
				}
				if got, _ := st.GetComponent(comp.ID); got.Status.AdvertiseHost != "10.0.0.1" {
					t.Fatalf("after Start AdvertiseHost = %q", got.Status.AdvertiseHost)
				}
			}
		})
	}
	// Without a seed, the daemon's own address, as before.
	rt := newFakeRuntime()
	st := newFakeStore()
	s := newTestService(rt, st)
	s.SetAdvertiseHost(func() string { return "10.0.0.2" })
	comp := mustDeploy(t, s, "plain")
	if got, _ := st.GetComponent(comp.ID); got.Status.AdvertiseHost != "10.0.0.2" {
		t.Fatalf("unseeded AdvertiseHost = %q", got.Status.AdvertiseHost)
	}
	// And on replace it is refused like the other create-only options.
	if _, _, err := s.UpsertWith(context.Background(), ComponentSpec{Name: "plain", Image: "img:v2"},
		CreateOptions{AdvertiseHost: "10.0.0.1"}); !errors.Is(err, ErrCreateOnlyOption) {
		t.Fatalf("err = %v", err)
	}
}
