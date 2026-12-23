package docker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/docker/docker/client"

	"github.com/qooqapp/qooq/internal/runtime"
)

// A removal the engine never answered is reported as such, so the restart
// manager can wait for it instead of creating a replacement that would fail
// the same way. An answer — even a refusal — is not.
func TestRemoveContainerTellsNoAnswerFromAnAnswer(t *testing.T) {
	// A unix socket path has a length limit; t.TempDir on macOS exceeds it.
	dir, err := os.MkdirTemp("/tmp", "qooq-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock") // nothing listens here
	cli, err := client.NewClientWithOpts(client.WithHost("unix://"+sock), client.WithVersion("1.43"))
	if err != nil {
		t.Fatal(err)
	}
	err = (&Adapter{cli: cli}).RemoveContainer(context.Background(), "c1", true)
	if !errors.Is(err, runtime.ErrEngineUnreachable) {
		t.Fatalf("missing socket: %v, want ErrEngineUnreachable", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"No such container: c1"}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	cli, err = client.NewClientWithOpts(client.WithHost(srv.URL), client.WithHTTPClient(srv.Client()), client.WithVersion("1.43"))
	if err != nil {
		t.Fatal(err)
	}
	err = (&Adapter{cli: cli}).RemoveContainer(context.Background(), "c1", true)
	if err == nil || errors.Is(err, runtime.ErrEngineUnreachable) {
		t.Fatalf("an answer from the engine: %v", err)
	}
}
