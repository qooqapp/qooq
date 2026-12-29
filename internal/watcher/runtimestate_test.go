package watcher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qooqapp/qooq/pkg/client"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

// A stand-in daemon, so the whole path runs — including the HTTP client and the
// JSON shape. A stub of ListComponents would test neither.
func fakeDaemon(t *testing.T, comps []client.ComponentResponse, status int) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"the daemon is having a bad day"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(comps)
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

func TestRuntimeStateFillsEndpointsAndPhase(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{
			Name: "api", Namespace: "acme--prod", Phase: "Running",
			Endpoints: []string{"http://192.168.1.9:19000"},
		},
	}, http.StatusOK)

	targets := []TargetResponse{{ComponentName: "api", Namespace: "acme--prod"}}
	w.attachRuntimeState(context.Background(), targets)

	if len(targets[0].Endpoints) != 1 || targets[0].Endpoints[0] != "http://192.168.1.9:19000" {
		t.Fatalf("endpoints = %v", targets[0].Endpoints)
	}
	if targets[0].ComponentPhase != "Running" {
		t.Errorf("phase = %q", targets[0].ComponentPhase)
	}
}

// The match is on (namespace, name). Matching on name alone would show one
// account the address of another account's component — two namespaces may each
// hold an "api", and that is the normal case, not an edge one.
func TestRuntimeStateMatchesNamespaceAndNameNotNameAlone(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{Name: "api", Namespace: "bob--prod", Phase: "Running",
			Endpoints: []string{"http://10.0.0.1:19000"}},
	}, http.StatusOK)

	// Alice's target, same component name, different namespace.
	targets := []TargetResponse{{ComponentName: "api", Namespace: "alice--prod"}}
	w.attachRuntimeState(context.Background(), targets)

	if len(targets[0].Endpoints) != 0 || targets[0].ComponentPhase != "" {
		t.Fatalf("another namespace's component was matched: %+v", targets[0])
	}
}

// A component with no namespace on the target is the offline default, and the
// daemon stores that as "default" — so the two have to be compared in the same
// spelling or nothing ever matches on a single-user install.
func TestRuntimeStateTreatsAnEmptyNamespaceAsDefault(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{Name: "web", Namespace: "default", Phase: "Running",
			Endpoints: []string{"http://127.0.0.1:8080"}},
	}, http.StatusOK)

	targets := []TargetResponse{{ComponentName: "web", Namespace: ""}}
	w.attachRuntimeState(context.Background(), targets)

	if len(targets[0].Endpoints) != 1 {
		t.Fatalf("a target with no namespace did not match the daemon's \"default\": %+v", targets[0])
	}
}

// A removed component is not where anything is running. Reporting its old
// address would send somebody to a container that no longer exists.
func TestRuntimeStateIgnoresRemovedComponents(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{Name: "api", Namespace: "acme--prod", Phase: "Removed",
			Endpoints: []string{"http://10.0.0.1:19000"}},
	}, http.StatusOK)

	targets := []TargetResponse{{ComponentName: "api", Namespace: "acme--prod"}}
	w.attachRuntimeState(context.Background(), targets)

	if len(targets[0].Endpoints) != 0 {
		t.Fatalf("a removed component was reported as running at %v", targets[0].Endpoints)
	}
}

// An unreachable daemon must not break the listing.
//
// What was built is still true and still worth showing, and failing the whole
// request would make a daemon that is merely restarting look like lost data.
func TestRuntimeStateLeavesTheListingIntactWhenTheDaemonIsDown(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, nil, http.StatusInternalServerError)

	targets := []TargetResponse{{
		Name: "acme--prod_api", ComponentName: "api", Namespace: "acme--prod",
		LastBuildStatus: "success",
	}}
	w.attachRuntimeState(context.Background(), targets)

	if targets[0].LastBuildStatus != "success" || targets[0].Name != "acme--prod_api" {
		t.Fatalf("the listing was damaged by an unreachable daemon: %+v", targets[0])
	}
	if targets[0].ComponentPhase != "" || len(targets[0].Endpoints) != 0 {
		t.Errorf("state was invented despite the daemon being down: %+v", targets[0])
	}
}

// A watcher with no daemon client configured is the shape several tests use;
// it must not panic.
func TestRuntimeStateWithNoClientIsANoOp(t *testing.T) {
	w := testWatcher(t, "open")
	targets := []TargetResponse{{ComponentName: "api", Namespace: "acme--prod"}}
	w.attachRuntimeState(context.Background(), targets)
	if targets[0].ComponentPhase != "" {
		t.Fatalf("state appeared with no client: %+v", targets[0])
	}
}

// "Could not read the daemon" and "the daemon has nothing for this target"
// both left every runtime field empty, so a caller deciding whether anything
// of a target is still running had to guess: guess running and a project with
// no service component waits forever, guess stopped and a database that is
// still running is copied hot. The two are now told apart.
func TestRuntimeStateSaysWhenTheDaemonCouldNotBeRead(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, nil, http.StatusInternalServerError)

	targets := []TargetResponse{
		{
			ComponentName: "api", Namespace: "acme--prod",
			Topology: &watcherclient.Topology{Services: []watcherclient.TopologyService{{Name: "db", Component: "api-db"}}},
		},
		{ComponentName: "web"},
	}
	w.attachRuntimeState(context.Background(), targets)

	for i := range targets {
		if targets[i].RuntimeError == "" {
			t.Fatalf("target %d: runtime_error is empty although the daemon answered 500", i)
		}
		if targets[i].ComponentAbsent {
			t.Fatalf("target %d: an unreadable daemon was reported as an absent app", i)
		}
	}
	if targets[0].Topology.Services[0].Absent {
		t.Fatal("an unreadable daemon was reported as an absent service")
	}
}

func TestRuntimeStateMarksMissingComponentsAbsent(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{Name: "web-db", Namespace: "acme--prod", Phase: "Exited", DesiredState: "Stopped"},
		// Removed reads as gone, the same as never created.
		{Name: "web-cache", Namespace: "acme--prod", Phase: "Removed"},
	}, http.StatusOK)

	targets := []TargetResponse{
		{
			ComponentName: "web", Namespace: "acme--prod",
			Topology: &watcherclient.Topology{Services: []watcherclient.TopologyService{
				{Name: "db", Component: "web-db"},
				{Name: "cache", Component: "web-cache"},
				{Name: "queue", Component: "web-queue"},
			}},
		},
		{ComponentName: "web-db", Namespace: "acme--prod"},
	}
	w.attachRuntimeState(context.Background(), targets)

	if targets[0].RuntimeError != "" || targets[1].RuntimeError != "" {
		t.Fatalf("runtime_error set after a successful read: %+v", targets)
	}
	if !targets[0].ComponentAbsent {
		t.Error("app with no component is not marked absent")
	}
	if targets[1].ComponentAbsent {
		t.Error("app with a component is marked absent")
	}
	svc := targets[0].Topology.Services
	if svc[0].Absent || svc[0].Phase != "Exited" {
		t.Errorf("existing service: %+v", svc[0])
	}
	if !svc[1].Absent || !svc[2].Absent {
		t.Errorf("removed or missing service not absent: %+v %+v", svc[1], svc[2])
	}
}

// A stored deploy_spec that does not parse has no known namespace. Read as
// default, a tenant's running app would be reported absent with no error.
func TestRuntimeStateWithAnUnreadableDeploySpecIsUnknown(t *testing.T) {
	w := testWatcher(t, "open")
	w.client = fakeDaemon(t, []client.ComponentResponse{
		{Name: "api", Namespace: "acme--prod", Phase: "Running"},
		{Name: "api", Namespace: "default", Phase: "Running"},
	}, http.StatusOK)

	tgt := Target{Name: "acme--prod_api", ComponentName: "api",
		DeploySpec: `{"namespace":"acme--prod","ports":5}`}
	targets := []TargetResponse{tgt.toResponse()}
	w.attachRuntimeState(context.Background(), targets)

	if targets[0].RuntimeError == "" || targets[0].ComponentAbsent || targets[0].ComponentPhase != "" {
		t.Fatalf("unreadable deploy_spec: %+v", targets[0])
	}
}
