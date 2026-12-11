package docker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/qooqapp/qooq/internal/runtime"
)

// The interface name is what the operator's firewall matches on ("-i qt+"), so
// its shape is the contract: the reserved prefix, within Linux's 15-character
// limit, and the same every time for the same network.
func TestTenantBridgeName(t *testing.T) {
	names := []string{
		"qooq-acme--prod-web",
		"qooq-acme--prod",
		"qooq-a-very-long-account-name-that-goes-on--and-a-namespace-too-api",
		"x",
	}
	seen := map[string]string{}
	for _, n := range names {
		got := TenantBridgeName(n)
		if len(got) > 15 {
			t.Errorf("%s: %q is %d characters, over IFNAMSIZ", n, got, len(got))
		}
		if !strings.HasPrefix(got, "qt") {
			t.Errorf("%s: %q lacks the qt prefix", n, got)
		}
		if again := TenantBridgeName(n); again != got {
			t.Errorf("%s: %q then %q, want a stable name", n, got, again)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("%s and %s both map to %q", prev, n, got)
		}
		seen[got] = n
	}
}

// networkAdapter is an Adapter on a stand-in engine with no networks, which
// hands every NetworkCreate body to created.
func networkAdapter(t *testing.T, created chan<- map[string]any) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/networks/create"):
			var body map[string]any
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &body); err != nil {
				t.Errorf("create body: %v", err)
			}
			created <- body
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"n1"}`)
		case strings.Contains(r.URL.Path, "/networks/"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"network not found"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()), client.WithVersion("1.43"))
	if err != nil {
		t.Fatal(err)
	}
	return &Adapter{cli: cli}
}

func TestATenantNetworkIsCreatedWithItsBridgeName(t *testing.T) {
	created := make(chan map[string]any, 1)
	a := networkAdapter(t, created)
	if err := a.EnsureNetwork(context.Background(), "qooq-acme--prod-web", runtime.NetworkOptions{Tenant: true}); err != nil {
		t.Fatal(err)
	}
	body := <-created
	opts, _ := body["Options"].(map[string]any)
	if got := opts["com.docker.network.bridge.name"]; got != TenantBridgeName("qooq-acme--prod-web") {
		t.Errorf("bridge.name = %v, want %s (body %v)", got, TenantBridgeName("qooq-acme--prod-web"), body)
	}
}

func TestANonTenantNetworkKeepsDockersBridgeName(t *testing.T) {
	created := make(chan map[string]any, 1)
	a := networkAdapter(t, created)
	if err := a.EnsureNetwork(context.Background(), "qooq-web", runtime.NetworkOptions{}); err != nil {
		t.Fatal(err)
	}
	body := <-created
	if opts, _ := body["Options"].(map[string]any); opts["com.docker.network.bridge.name"] != nil {
		t.Errorf("a non-tenant network was given a bridge name: %v", body)
	}
	if body["Driver"] != "bridge" {
		t.Errorf("driver = %v, want bridge", body["Driver"])
	}
}
