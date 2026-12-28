package watcher

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qooqapp/qooq/pkg/client"
	"github.com/qooqapp/qooq/pkg/watcherclient"
)

// servicesStub is a stateful qooqd for stop/start with services: components
// keep a phase, a started service only becomes ready after a few polls (its
// health probe), and every action and every observed readiness is logged in
// order.
type servicesStub struct {
	mu       sync.Mutex
	comps    []client.ComponentResponse
	events   []string // "stop <name>", "start <name>", "ready <name>", "upsert <name>"
	polls    map[string]int
	notReady string // this component never becomes ready (gives up)
	failStop string // the next stop of this component answers 500, once
}

func (d *servicesStub) find(id string) *client.ComponentResponse {
	for i := range d.comps {
		if d.comps[i].ID == id {
			return &d.comps[i]
		}
	}
	return nil
}

func (d *servicesStub) start(t *testing.T) *client.Client {
	t.Helper()
	d.polls = map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		reply := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && path == "/v1/components":
			reply(d.comps)
		case r.Method == http.MethodPut && path == "/v1/components":
			var req client.DeployRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			d.events = append(d.events, "upsert "+req.Name)
			for i := range d.comps {
				if d.comps[i].Name == req.Name {
					c := &d.comps[i]
					c.Phase, c.DesiredState, c.HealthyAt = "Running", "Running", time.Time{}
					d.polls[c.ID] = 0
					reply(c)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/stop"):
			c := d.find(strings.TrimSuffix(strings.TrimPrefix(path, "/v1/components/"), "/stop"))
			if c.ContainerID == "" {
				// What qooqd answers for a component with no container.
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"no container to stop"}`))
				return
			}
			if c.Name == d.failStop {
				d.failStop = ""
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"internal error"}`))
				return
			}
			c.Phase, c.DesiredState = "Exited", "Stopped"
			d.events = append(d.events, "stop "+c.Name)
			reply(c)
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/start"):
			c := d.find(strings.TrimSuffix(strings.TrimPrefix(path, "/v1/components/"), "/start"))
			c.Phase, c.DesiredState, c.HealthyAt = "Running", "Running", time.Time{}
			d.polls[c.ID] = 0
			d.events = append(d.events, "start "+c.Name)
			reply(c)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/components/"):
			c := d.find(strings.TrimPrefix(path, "/v1/components/"))
			if c == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if c.Name == d.notReady && c.Phase == "Running" {
				c.Phase, c.RestartExhausted = "Exited", true
			}
			if c.Phase == "Running" && c.HealthCheck != nil && c.HealthyAt.IsZero() {
				d.polls[c.ID]++
				if d.polls[c.ID] >= 2 {
					c.HealthyAt = time.Now()
					d.events = append(d.events, "ready "+c.Name)
				}
			}
			reply(c)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

func (d *servicesStub) log() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.events...)
}

// servicesTarget is target "app" (default namespace) with services db and
// cache, plus a dropped one, all running.
func servicesTarget(t *testing.T) (*servicesStub, *Watcher) {
	t.Helper()
	quickTimeouts(t, 2*time.Second, time.Second, 5*time.Millisecond)
	probe := &client.HealthCheckSpec{Type: "exec", ExecCommand: []string{"true"}}
	d := &servicesStub{comps: []client.ComponentResponse{
		{ID: "a", Name: "app", Namespace: client.DefaultNamespace, Phase: "Running", DesiredState: "Running", ContainerID: "ca"},
		// Exactly what deployService asks for, so serviceUnchanged holds.
		{ID: "d", Name: "app-db", Namespace: client.DefaultNamespace, Phase: "Running", DesiredState: "Running", HealthCheck: probe,
			Image: "postgres:16-alpine", RestartPolicy: "always", Ingress: &client.IngressSpec{Off: true}, ContainerID: "cd"},
		{ID: "k", Name: "app-cache", Namespace: client.DefaultNamespace, Phase: "Running", DesiredState: "Running", HealthCheck: probe, ContainerID: "ck"},
		{ID: "o", Name: "app-old", Namespace: client.DefaultNamespace, Phase: "Running", DesiredState: "Running", ContainerID: "co"},
		{ID: "x", Name: "app-db", Namespace: "other", Phase: "Running", DesiredState: "Running", ContainerID: "cx"},
	}}
	w, tg := lifecycleWatcher(t, nil)
	w.client = d.start(t)
	topo := encodeTopology([]watcherclient.TopologyService{
		{Name: "db", Component: "app-db", Type: "postgres"},
		{Name: "cache", Component: "app-cache", Type: "redis"},
		{Name: "old", Component: "app-old", Type: "redis", Dropped: true},
	}, nil)
	if err := w.db.Model(&Target{}).Where("id = ?", tg.ID).Update("topology", topo).Error; err != nil {
		t.Fatal(err)
	}
	return d, w
}

func indexOf(events []string, e string) int {
	for i, v := range events {
		if v == e {
			return i
		}
	}
	return -1
}

// Stop with services takes the app down first, then every service the target
// owns (the dropped one too), and nothing in another namespace.
func TestStopWithServicesStopsAppThenServices(t *testing.T) {
	d, w := servicesTarget(t)
	rec := call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/stop?services=1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d; %s", rec.Code, rec.Body.String())
	}
	ev := d.log()
	app := indexOf(ev, "stop app")
	for _, svc := range []string{"app-db", "app-cache", "app-old"} {
		if i := indexOf(ev, "stop "+svc); i < 0 || i < app {
			t.Errorf("%s stopped at %d, app at %d; events %v (want app first)", svc, i, app, ev)
		}
	}
	if app < 0 {
		t.Fatalf("app not stopped: %v", ev)
	}
	if d.find("x").Phase != "Running" {
		t.Error("stopped another namespace's component")
	}
	// Again: everything already stopped is fine. The app is stopped again
	// (the plain stop's logic, idempotent on qooqd); no service is asked.
	before := len(d.log())
	rec = call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/stop?services=true")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("second stop = %d; %s", rec.Code, rec.Body.String())
	}
	if more := d.log()[before:]; strings.Join(more, ",") != "stop app" {
		t.Fatalf("second stop asked %v, want only the app again", more)
	}
}

// One service failing to stop: 502 with what was stopped left stopped; a
// retry stops only what is left.
func TestStopWithServicesPartialFailureRetry(t *testing.T) {
	d, w := servicesTarget(t)
	d.failStop = "app-cache"
	r := lifecycleRouter(w)
	if rec := call(r, http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; %s", rec.Code, rec.Body.String())
	}
	if d.find("d").DesiredState != "Stopped" || d.find("k").DesiredState != "Running" {
		t.Fatalf("after the failure: db %s, cache %s", d.find("d").DesiredState, d.find("k").DesiredState)
	}
	before := len(d.log())
	if rec := call(r, http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusNoContent {
		t.Fatalf("retry = %d; %s", rec.Code, rec.Body.String())
	}
	var services []string
	for _, e := range d.log()[before:] {
		if e != "stop app" {
			services = append(services, e)
		}
	}
	if strings.Join(services, ",") != "stop app-cache,stop app-old" {
		t.Fatalf("retry stopped services %v, want only the ones still running", services)
	}
}

// A service with no container (a create that never finished) cannot be
// writing anything; qooqd cannot stop it either. Skipped, not a 502.
func TestStopWithServicesSkipsAServiceWithoutContainer(t *testing.T) {
	d, w := servicesTarget(t)
	d.mu.Lock()
	d.find("d").ContainerID, d.find("d").Phase = "", "Failed"
	d.mu.Unlock()
	if rec := call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; %s", rec.Code, rec.Body.String())
	}
	if indexOf(d.log(), "stop app-cache") < 0 {
		t.Fatalf("the other services were not stopped: %v", d.log())
	}
}

// No app component: stop with services treats the app as down and still
// stops the services; start with services keeps the 409.
func TestWithServicesAndNoAppComponent(t *testing.T) {
	d, w := servicesTarget(t)
	d.mu.Lock()
	d.comps = d.comps[1:]
	d.mu.Unlock()
	r := lifecycleRouter(w)
	if rec := call(r, http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusNoContent {
		t.Fatalf("stop = %d, want 204; %s", rec.Code, rec.Body.String())
	}
	if indexOf(d.log(), "stop app-db") < 0 {
		t.Fatalf("services left running: %v", d.log())
	}
	before := len(d.log())
	if rec := call(r, http.MethodPost, "/v1/targets/app/start?services=1"); rec.Code != http.StatusConflict {
		t.Fatalf("start = %d, want 409; %s", rec.Code, rec.Body.String())
	}
	if len(d.log()) != before {
		t.Fatalf("start acted without an app: %v", d.log()[before:])
	}
}

// A deploy holding the target's lock: with services both verbs answer 423 and
// touch nothing; without, they behave as they always have.
func TestWithServicesRefusedDuringADeploy(t *testing.T) {
	d, w := servicesTarget(t)
	unlock := w.lockTarget("app")
	defer unlock()
	r := lifecycleRouter(w)
	for _, path := range []string{"/v1/targets/app/stop?services=1", "/v1/targets/app/start?services=1"} {
		if rec := call(r, http.MethodPost, path); rec.Code != http.StatusLocked {
			t.Fatalf("%s = %d, want 423; %s", path, rec.Code, rec.Body.String())
		}
	}
	if len(d.log()) != 0 {
		t.Fatalf("acted during a deploy: %v", d.log())
	}
	if rec := call(r, http.MethodPost, "/v1/targets/app/stop"); rec.Code != http.StatusNoContent {
		t.Fatalf("plain stop = %d, want 204 (no lock taken)", rec.Code)
	}
}

// A service that is already running is not restarted (that would only reset
// its readiness) but is still waited on before the app.
func TestStartWithServicesWaitsOnARunningService(t *testing.T) {
	d, w := servicesTarget(t)
	d.mu.Lock()
	d.find("a").Phase, d.find("a").DesiredState = "Exited", "Stopped"
	d.mu.Unlock()
	if rec := call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/start?services=1"); rec.Code != http.StatusNoContent {
		t.Fatalf("start = %d; %s", rec.Code, rec.Body.String())
	}
	ev := d.log()
	if indexOf(ev, "start app-db") >= 0 || indexOf(ev, "start app-cache") >= 0 {
		t.Fatalf("restarted a running service: %v", ev)
	}
	if r, a := indexOf(ev, "ready app-db"), indexOf(ev, "start app"); r < 0 || a < r {
		t.Fatalf("events = %v, want app-db ready before the app", ev)
	}
}

// Start with services brings each service up and waits for its probe before
// the app starts; the dropped service stays stopped.
func TestStartWithServicesWaitsForReadyBeforeApp(t *testing.T) {
	d, w := servicesTarget(t)
	r := lifecycleRouter(w)
	if rec := call(r, http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusNoContent {
		t.Fatalf("stop = %d", rec.Code)
	}
	rec := call(r, http.MethodPost, "/v1/targets/app/start?services=1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("start = %d; %s", rec.Code, rec.Body.String())
	}
	ev := d.log()
	app := indexOf(ev, "start app")
	if app < 0 {
		t.Fatalf("app not started: %v", ev)
	}
	for _, svc := range []string{"app-db", "app-cache"} {
		s, ready := indexOf(ev, "start "+svc), indexOf(ev, "ready "+svc)
		if s < 0 || ready < 0 || !(s < ready && ready < app) {
			t.Errorf("%s: start %d, ready %d, app %d; events %v (want start < ready < app)", svc, s, ready, app, ev)
		}
	}
	if indexOf(ev, "start app-old") >= 0 {
		t.Error("started a service the manifest dropped")
	}
}

// A service that does not become ready: 502, and the app is not started.
func TestStartWithServicesNotReadyLeavesAppStopped(t *testing.T) {
	d, w := servicesTarget(t)
	r := lifecycleRouter(w)
	call(r, http.MethodPost, "/v1/targets/app/stop?services=1")
	d.mu.Lock()
	d.notReady = "app-db"
	d.mu.Unlock()
	rec := call(r, http.MethodPost, "/v1/targets/app/start?services=1")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; %s", rec.Code, rec.Body.String())
	}
	if indexOf(d.log(), "start app") >= 0 {
		t.Fatalf("app started although its database is not ready: %v", d.log())
	}
}

// A declared service with no component: 409, nothing started.
func TestStartWithServicesMissingServiceIs409(t *testing.T) {
	d, w := servicesTarget(t)
	d.mu.Lock()
	d.comps = d.comps[:1]
	d.comps[0].Phase, d.comps[0].DesiredState = "Exited", "Stopped"
	d.mu.Unlock()
	rec := call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/start?services=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; %s", rec.Code, rec.Body.String())
	}
	if len(d.log()) != 0 {
		t.Fatalf("acted anyway: %v", d.log())
	}
}

// Without the flag, stop and start touch the app and nothing else — what the
// console and `qooq watch stop/start` have always done.
func TestStopStartWithoutServicesTouchOnlyTheApp(t *testing.T) {
	d, w := servicesTarget(t)
	r := lifecycleRouter(w)
	for _, path := range []string{"/v1/targets/app/stop", "/v1/targets/app/start", "/v1/targets/app/stop?services=0"} {
		if rec := call(r, http.MethodPost, path); rec.Code != http.StatusNoContent {
			t.Fatalf("%s = %d; %s", path, rec.Code, rec.Body.String())
		}
	}
	want := []string{"stop app", "start app", "stop app"}
	if ev := d.log(); strings.Join(ev, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", ev, want)
	}
}

// After a stop with services, the next deploy must bring a stopped database
// back: serviceUnchanged only skips a service that is Running, so a stopped
// one with the same spec is upserted (which starts it) and waited on.
func TestDeployStartsAServiceStoppedWithTheTarget(t *testing.T) {
	d, w := servicesTarget(t)
	call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/stop?services=1")
	svc := resolvedService{name: "db", component: "app-db", image: "postgres:16-alpine", health: &client.HealthCheckSpec{Type: "exec", ExecCommand: []string{"true"}}}
	// The precondition that makes this test mean something: the stopped
	// service matches the request, so only its phase can cause the upsert.
	d.mu.Lock()
	existing := *d.find("d")
	d.mu.Unlock()
	if !serviceUnchanged(&existing, client.DeployRequest{Image: svc.image, RestartPolicy: "always",
		Ingress: &client.IngressSpec{Off: true}, HealthCheck: svc.health}) {
		t.Fatal("fixture: the stopped service does not match the request")
	}
	done := make(chan error, 1)
	go func() {
		done <- w.deployService(context.Background(), &Target{Name: "app"}, svc, client.DefaultNamespace, "", "")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("deployService: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deployService hung on a stopped service")
	}
	ev := d.log()
	if u, r := indexOf(ev, "upsert app-db"), indexOf(ev, "ready app-db"); u < 0 || r < u {
		t.Fatalf("events = %v, want the stopped service upserted and then ready", ev)
	}
}

// Another watcher sharing the database working on the target: 423 as well.
func TestWithServicesRefusedWhileAnotherWatcherHoldsTheClaim(t *testing.T) {
	d, w := servicesTarget(t)
	w.instanceID = "watcher-a"
	if err := w.db.Model(&Target{}).Where("name = ?", "app").Updates(map[string]any{
		"claimed_by": "watcher-b", "claimed_until": time.Now().Add(time.Hour),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if rec := call(lifecycleRouter(w), http.MethodPost, "/v1/targets/app/stop?services=1"); rec.Code != http.StatusLocked {
		t.Fatalf("status = %d, want 423; %s", rec.Code, rec.Body.String())
	}
	if len(d.log()) != 0 {
		t.Fatalf("acted under another watcher's claim: %v", d.log())
	}
}
