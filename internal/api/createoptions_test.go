package api

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/qooqapp/qooq/pkg/client"
)

// The create-only fields reach core through both verbs, and the replace path
// refuses them with 409.
func TestDeployRequestCreateOptions(t *testing.T) {
	for _, verb := range []string{http.MethodPost, http.MethodPut} {
		t.Run(verb, func(t *testing.T) {
			h := newTestHandler(newTestService(t, nil))
			path := "/v1/components"
			if verb == http.MethodPost {
				path = "/v1/components/"
			}
			body := client.DeployRequest{Name: "db", Image: "fake:v2", PreviousImage: "fake:v1", DesiredState: "Stopped"}
			rec := serve(h, jsonReq(t, verb, path, body))
			if rec.Code != http.StatusCreated {
				t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
			}
			got := decodeComponent(t, rec)
			if got.PreviousImage != "fake:v1" || got.DesiredState != "Stopped" || got.Phase != "Exited" {
				t.Fatalf("got previous=%q desired=%q phase=%q", got.PreviousImage, got.DesiredState, got.Phase)
			}

			// Replace with a create-only field: refused, nothing changed.
			rec = serve(h, jsonReq(t, http.MethodPut, "/v1/components", client.DeployRequest{Name: "db", Image: "fake:v3", PreviousImage: "x"}))
			if rec.Code != http.StatusConflict {
				t.Fatalf("replace with previous_image: %d, want 409; %s", rec.Code, rec.Body.String())
			}
			rec = serve(h, jsonReq(t, http.MethodGet, "/v1/components/"+got.ID, nil))
			if after := decodeComponent(t, rec); after.Image != "fake:v2" || after.PreviousImage != "fake:v1" {
				t.Fatalf("refused replace changed it: image=%s previous=%s", after.Image, after.PreviousImage)
			}
		})
	}
}

func TestDeployRequestBadDesiredState(t *testing.T) {
	h := newTestHandler(newTestService(t, nil))
	rec := serve(h, jsonReq(t, http.MethodPost, "/v1/components/", client.DeployRequest{Name: "x", Image: "fake:v1", DesiredState: "paused"}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// Command is echoed, so a component can be recreated from its response.
func TestComponentResponseCarriesCommand(t *testing.T) {
	h := newTestHandler(newTestService(t, nil))
	rec := serve(h, jsonReq(t, http.MethodPost, "/v1/components/", client.DeployRequest{Name: "x", Image: "fake:v1", Command: []string{"serve", "--port", "80"}}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got := decodeComponent(t, rec).Command; len(got) != 3 || got[0] != "serve" {
		t.Fatalf("command = %v", got)
	}
}

// A component recreated with the source machine's address, whose env still
// names it, is reported stale on this daemon.
func TestDeployRequestAdvertiseHostMakesStale(t *testing.T) {
	svc := newTestService(t, nil)
	svc.SetAdvertiseHost(func() string { return "10.0.0.2" })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := NewRouter(svc, log, "", "127.0.0.1:7777", nil, NewAdvertiseHost("10.0.0.2"), nil)
	body := client.DeployRequest{Name: "web", Image: "fake:v1", AdvertiseHost: "10.0.0.1", DesiredState: "stopped",
		Env: map[string]string{"API_URL": "http://10.0.0.1:19001"}}
	rec := serve(h, jsonReq(t, http.MethodPost, "/v1/components/", body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got := decodeComponent(t, rec)
	if got.AdvertiseHost != "10.0.0.1" || got.AdvertiseHostAtDeploy != "10.0.0.1" || got.AdvertiseHostNow != "10.0.0.2" {
		t.Fatalf("advertise=%q at_deploy=%q now=%q", got.AdvertiseHost, got.AdvertiseHostAtDeploy, got.AdvertiseHostNow)
	}
}
