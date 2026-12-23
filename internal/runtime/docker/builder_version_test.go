package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"

	"github.com/qooqapp/qooq/internal/runtime"
)

// Every build asks for the classic builder by name: the registry allowlist
// and the build-step tracking are only right for it.
func TestBuildsAskForTheClassicBuilder(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/build") {
			got = r.URL.Query().Get("version")
		}
		http.Error(w, `{"message":"stop here"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()), client.WithVersion("1.43"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = (&Adapter{cli: cli}).BuildImage(context.Background(), strings.NewReader(""), runtime.BuildOptions{Tags: []string{"x:1"}})
	if got != "1" {
		t.Fatalf("builder version = %q, want 1 (classic)", got)
	}
}
