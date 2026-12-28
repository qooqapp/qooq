package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/qooqapp/qooq/pkg/client"
)

// A response says which host ports the daemon chose: that is what lets a
// restore on another node treat the number as a preference. A pinned port
// carries no flag, and a request's auto_assigned is ignored.
func TestResponseCarriesAutoAssigned(t *testing.T) {
	h := newTestHandler(newTestService(t, nil))
	body := client.DeployRequest{Name: "web", Image: "fake:v1", Ports: []client.PortSpec{
		{ContainerPort: 8080, AutoHost: true},
		{ContainerPort: 9090, HostPort: 41777},
		{ContainerPort: 9191, HostPort: 41778, AutoAssigned: true},
	}}
	rec := serve(h, jsonReq(t, http.MethodPost, "/v1/components/", body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"auto_assigned":true`) {
		t.Fatalf("no auto_assigned in %s", rec.Body.String())
	}
	got := decodeComponent(t, rec)
	if len(got.Ports) != 3 {
		t.Fatalf("ports = %+v", got.Ports)
	}
	if p := got.Ports[0]; !p.AutoAssigned || p.AutoHost || p.HostPort == 0 {
		t.Errorf("auto port = %+v, want a chosen port marked auto_assigned", p)
	}
	if p := got.Ports[1]; p.AutoAssigned || p.HostPort != 41777 {
		t.Errorf("pinned port = %+v, want 41777 without auto_assigned", p)
	}
	if p := got.Ports[2]; p.AutoAssigned || p.HostPort != 41778 {
		t.Errorf("request-side auto_assigned was honoured: %+v", p)
	}
}
